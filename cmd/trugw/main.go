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
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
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
	Starters          []string // names of the starters in starterOrg; the first is the default

	// Customizations (custom.go); off without the key.
	AIKey, AIModel, AIURL string // Anthropic, or who has its API
	GatewayHost           string // of this server, for the throwaway pods
	CustomJobs            int
	CustomCopy            string // gets a copy of the mail with the finished app; empty: nobody
	CustomPerHour         int
	CustomMaxCost         float64 // dollars, for one request
	CustomTimeout         time.Duration
}

const (
	starterOrg = "trustable-ai"
	// firstStarter made every app before accounts recorded theirs.
	firstStarter = "trureact"
)

var starterPattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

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
		Idle:  dur("IDLE", 30*time.Minute),
		AIKey: strings.TrimSpace(getenv("ANTHROPIC_API_KEY")), AIModel: str("ANTHROPIC_MODEL", "claude-opus-5-6"), AIURL: strings.TrimSuffix(strings.TrimRight(str("ANTHROPIC_BASE_URL", anthropicURL), "/"), "/v1"),
		GatewayHost: str("GATEWAY_HOST", "trugw.trustant-gateway.svc.cluster.local"),
		CustomJobs:  num("CUSTOM_JOBS", 2), CustomPerHour: num("CUSTOM_PER_HOUR", 3), CustomCopy: str("CUSTOM_COPY", "info@nuvolaris.io"), CustomMaxCost: float64(num("CUSTOM_MAX_COST", 2)),
		CustomTimeout: dur("CUSTOM_TIMEOUT", 30*time.Minute),
	}
	c.CleanerURL = str("CLEANER_URL", "http://trugw-cleaner."+c.OpsNamespace+".svc.cluster.local:8080")
	c.BaseURL = "https://" + c.Domain
	if u, err := url.Parse(c.BaseURL); err != nil || u.Host != c.Domain || strings.ContainsAny(c.Domain, "/:@ ") {
		errs = append(errs, fmt.Errorf("DOMAIN %q is not a host name", c.Domain))
	}
	for _, name := range strings.Split(str("STARTERS", firstStarter), ",") {
		name = strings.TrimSpace(name)
		if !starterPattern.MatchString(name) || slices.Contains(c.Starters, name) {
			errs = append(errs, fmt.Errorf("STARTERS: %q is not a starter name, or is there twice", name))
		}
		c.Starters = append(c.Starters, name)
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

	accesses  *limiter // notified per hour
	lookupTXT func(ctx context.Context, name string) ([]string, error)

	custom *customizer // nil when it is off

	disabled disabledSet // the connections that use Trustant Desktop instead

	removal sync.Mutex // held while a user is being deleted

	mu     sync.Mutex
	logins map[string]*login // sign-ins in progress, by the id their page has
	codes  map[string]authCode
	full   bool           // the operator was told that the server is full
	work   sync.WaitGroup // work in the background
}

func newGateway(cfg Config, store *Store, cluster Cluster, mail Mailer, now func() time.Time) *Gateway {
	g := &Gateway{cfg: cfg, store: store, cluster: cluster, mail: mail, now: now,
		pods:    newPodManager(cluster, cfg.MaxPods, cfg.Idle, now),
		signups: newLimiter(time.Hour), mails: newLimiter(time.Hour),
		accesses: newLimiter(time.Hour), lookupTXT: net.DefaultResolver.LookupTXT,
		logins: map[string]*login{}, codes: map[string]authCode{}}
	g.custom = newCustomizer(g)
	return g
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

	const resourcePath, serverPath = "/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server"
	// /mcp, and /mcp/<starter> for each starter: the same server, but the path
	// tells the connect page what to make a new app from (starterOf).
	endpoints := []string{"/mcp"}
	for _, name := range g.cfg.Starters {
		endpoints = append(endpoints, "/mcp/"+name)
	}
	resource := func(endpoint string) http.Handler {
		return auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource: g.cfg.BaseURL + endpoint, AuthorizationServers: []string{g.cfg.BaseURL},
			BearerMethodsSupported: []string{"header"}, ResourceName: "Trustant"})
	}
	mux.Handle(resourcePath, resource("/mcp"))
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
	for _, endpoint := range append([]string{""}, endpoints...) {
		p := serverPath + endpoint
		mux.HandleFunc("GET "+p, open(g.handleServerMetadata))
		mux.HandleFunc("OPTIONS "+p, open(nil))
	}
	for p, h := range map[string]http.HandlerFunc{"/oauth/register": g.handleClient, "/oauth/token": g.handleToken} {
		mux.HandleFunc("POST "+p, open(h))
		mux.HandleFunc("OPTIONS "+p, open(nil))
	}

	// mobifatt calls these from its own address.
	for p, h := range map[string]http.HandlerFunc{"POST /custom": g.handleCustom, "POST /custom/{id}/activate": g.handleActivate, "GET /custom/{id}": g.handleCustomState} {
		mux.HandleFunc(p, open(h))
	}
	mux.HandleFunc("OPTIONS /custom", open(nil))
	mux.HandleFunc("OPTIONS /custom/", open(nil))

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
	for _, endpoint := range endpoints {
		mux.Handle(resourcePath+endpoint, resource(endpoint))
		mux.Handle(endpoint, auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: g.cfg.BaseURL + resourcePath + endpoint})(http.HandlerFunc(g.handleMCP)))
	}

	g.registerPages(mux)
	return mux
}

func serve(ctx context.Context, addr string, h http.Handler) {
	server := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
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

const localAddr = "127.0.0.1:8081"

// command runs "cleaner", the service, or one of the two steps that
// util/delete-user.sh starts with kubectl exec: "clean <name>" in the cleaner's
// pod, "forget <name>" in the gateway's.
func command(ctx context.Context, args []string) error {
	if len(args) == 2 && (!namePattern.MatchString(args[1]) || reservedNames[args[1]]) {
		return fmt.Errorf("%q is not a user name", args[1])
	}
	switch {
	case len(args) == 1 && args[0] == "cleaner":
		c, err := newCleaner(os.Getenv)
		if err != nil {
			return err
		}
		log.Print("trugw cleaner on :8080")
		serve(ctx, ":8080", c.handler())
		return nil
	case len(args) == 2 && args[0] == "clean":
		c, err := newCleaner(os.Getenv)
		if err != nil {
			return err
		}
		n, err := c.cleanRemoved(ctx, args[1])
		if err == nil {
			log.Printf("cleaned %s: %d documents", args[1], n)
		}
		return err
	case len(args) == 2 && args[0] == "forget":
		return askForget(ctx, "http://"+localAddr, args[1])
	}
	return errors.New("usage: trugw [cleaner | clean <name> | forget <name>]")
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if len(os.Args) > 1 { // never start a second gateway on a command it does not know
		if err := command(ctx, os.Args[1:]); err != nil {
			log.Fatal(err)
		}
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
		g.custom.resume(ctx)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				g.pods.stopIdle(ctx)
				g.cleanup(false)
				g.custom.start()
				g.disabled.prune(g.now())
			case <-ctx.Done():
				return
			}
		}
	}()
	log.Printf("trugw for %s on :8080", cfg.Domain)
	go serve(ctx, localAddr, g.localHandler())
	if g.custom != nil {
		go serve(ctx, internalAddr, g.custom.internalHandler())
	}
	serve(ctx, ":8080", g.handler())
}
