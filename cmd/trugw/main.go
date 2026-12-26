// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// trugw is the Trustant gateway (spec/311-trugw-gateway.md): the public,
// multi-user MCP server. It signs users in (OAuth) with their email and a code
// mailed to it, gives each one an application in a pod of its own, and forwards
// /mcp to that pod (spec/373-gateway-registration.md). "trugw cleaner" is its
// internal helper that frees the names of removed users.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

type Config struct {
	Domain            string // try.trustant.ai
	BaseURL           string // https://<Domain>
	DataDir           string
	OpsDomain         string // the cluster's own domain, miniops.me
	OpsNamespace      string
	PodNamespace      string
	TraefikURL        string
	ProvisioningToken string
	UserImage         string
	PodCPU, PodMemory string
	FastmailToken     string
	FastmailSession   string
	MailFrom          string
	MailNotify        string
	NotifyURL         string // posts to the operators' chat; empty: no notice
	MaxAccounts       int
	MaxPods           int
	SignupsPerAddr    int
	SignupsPerHour    int
	CleanerURL        string
	Idle              time.Duration
}

func (c Config) appURL(name string) string { return "https://" + name + "." + c.Domain }

func loadConfig(getenv func(string) string) (Config, error) {
	var errs []error
	str := func(key, def string) string {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			v = def
		}
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is not set", key))
		}
		return v
	}
	num := func(key string, def int) int {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("%s must be a positive number", key))
		}
		return n
	}
	dur := func(key string, def time.Duration) time.Duration {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be a duration such as 24h", key))
		}
		return d
	}
	c := Config{
		Domain: str("DOMAIN", ""), DataDir: str("DATA_DIR", "/data"),
		OpsDomain: str("OPS_DOMAIN", "miniops.me"), OpsNamespace: str("OPS_NAMESPACE", "openserverless"),
		PodNamespace:      str("POD_NAMESPACE", "trustant-users"),
		TraefikURL:        str("TRAEFIK_URL", "http://traefik.kube-system.svc.cluster.local"),
		ProvisioningToken: str("PROVISIONING_TOKEN", ""), UserImage: str("USER_IMAGE", ""),
		PodCPU: str("POD_CPU", "1"), PodMemory: str("POD_MEMORY", "2Gi"),
		FastmailToken: str("FASTMAIL_TOKEN", ""), FastmailSession: str("FASTMAIL_SESSION", fastmailSession), MailFrom: str("MAIL_FROM", ""), MailNotify: str("MAIL_NOTIFY", "info@trustant.ai"),
		NotifyURL:   str("NOTIFY_URL", "https://trustant.ai/v1/notify"),
		MaxAccounts: num("MAX_ACCOUNTS", 100), MaxPods: num("MAX_PODS", 20),
		SignupsPerAddr: num("SIGNUPS_PER_ADDRESS", 3), SignupsPerHour: num("SIGNUPS_PER_HOUR", 20),
		Idle: dur("IDLE", 30*time.Minute),
	}
	c.CleanerURL = str("CLEANER_URL", "http://trugw-cleaner."+c.OpsNamespace+".svc.cluster.local:8080")
	c.BaseURL = "https://" + c.Domain
	if u, err := url.Parse(c.BaseURL); err != nil || u.Host != c.Domain || strings.ContainsAny(c.Domain, "/:@ ") {
		errs = append(errs, fmt.Errorf("DOMAIN %q is not a host name", c.Domain))
	}
	return c, errors.Join(errs...)
}

type Gateway struct {
	cfg     Config
	store   *Store
	cluster Cluster
	pods    *podManager
	mail    Mailer
	now     func() time.Time

	signups *limiter // per hour
	mails   *limiter // codes sent per hour

	disabled disabledSet // the connections that use Trustant Desktop instead

	mu      sync.Mutex
	logins  map[string]*login // sign-ins in progress, by the id their page has
	codes   map[string]authCode
	full    bool            // the operator was told that the server is full
	missing map[string]bool // accounts whose user was not in the last list (watch)
	work    sync.WaitGroup  // work in the background
}

func newGateway(cfg Config, store *Store, cluster Cluster, mail Mailer, now func() time.Time) *Gateway {
	return &Gateway{cfg: cfg, store: store, cluster: cluster, mail: mail, now: now,
		pods:    newPodManager(cluster, cfg.MaxPods, cfg.Idle, now),
		signups: newLimiter(time.Hour), mails: newLimiter(time.Hour), logins: map[string]*login{}, codes: map[string]authCode{}}
}

func bearer(r *http.Request) string {
	if f := strings.Fields(r.Header.Get("Authorization")); len(f) == 2 && strings.EqualFold(f[0], "bearer") {
		return f[1]
	}
	return ""
}

func (g *Gateway) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	metadataURL := g.cfg.BaseURL + "/.well-known/oauth-protected-resource/mcp"
	resource := auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource: g.cfg.BaseURL + "/mcp", AuthorizationServers: []string{g.cfg.BaseURL},
		BearerMethodsSupported: []string{"header"}, ResourceName: "Trustant"})
	mux.Handle("/.well-known/oauth-protected-resource", resource)
	mux.Handle("/.well-known/oauth-protected-resource/mcp", resource)
	// Public documents and endpoints without cookies: any origin may call them.
	open := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, MCP-Protocol-Version")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			h(w, r)
		}
	}
	for _, p := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-authorization-server/mcp"} {
		mux.HandleFunc("GET "+p, open(g.handleServerMetadata))
		mux.HandleFunc("OPTIONS "+p, open(nil))
	}
	for p, h := range map[string]http.HandlerFunc{"/oauth/register": g.handleClient, "/oauth/token": g.handleToken} {
		mux.HandleFunc("POST "+p, open(h))
		mux.HandleFunc("OPTIONS "+p, open(nil))
	}

	verifier := func(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		if expires, ok := g.goneToken(token); ok {
			return &auth.TokenInfo{Expiration: expires}, nil
		}
		a, expires, ok := g.tokenUser(token)
		if !ok {
			return nil, fmt.Errorf("%w: sign in again", auth.ErrInvalidToken)
		}
		return &auth.TokenInfo{UserID: a.Name, Expiration: expires}, nil
	}
	mux.Handle("/mcp", auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{ResourceMetadataURL: metadataURL})(http.HandlerFunc(g.handleMCP)))

	g.registerPages(mux)
	return mux
}

func serve(ctx context.Context, h http.Handler) {
	server := &http.Server{Addr: ":8080", Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if len(os.Args) > 1 && os.Args[1] == "cleaner" {
		c, err := newCleaner(os.Getenv)
		if err != nil {
			log.Fatal(err)
		}
		log.Print("trugw cleaner on :8080")
		serve(ctx, c.handler())
		return
	}
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	store, err := openStore(filepath.Join(cfg.DataDir, "state.json"), time.Now)
	if err != nil {
		log.Fatal(err)
	}
	cluster, err := newKubeCluster(cfg)
	if err != nil {
		log.Fatal(err)
	}
	g := newGateway(cfg, store, cluster, newFastmail(cfg.FastmailToken, cfg.MailFrom, cfg.FastmailSession), time.Now)
	if err := g.pods.adopt(ctx); err != nil {
		log.Fatal(err)
	}
	go func() {
		g.cleanup(true)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				g.pods.stopIdle(ctx)
				g.watch(ctx)
				g.cleanup(false)
				g.disabled.prune(g.now())
			case <-ctx.Done():
				return
			}
		}
	}()
	log.Printf("trugw for %s on :8080", cfg.Domain)
	serve(ctx, g.handler())
}
