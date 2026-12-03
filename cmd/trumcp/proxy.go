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

package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// browserProxy serves the current app (Vite) while one is active, else the
// Trustant app list, on a free loopback port. It injects no credentials.
type browserProxy struct {
	v    *vm
	ln   net.Listener
	port string

	mu  sync.Mutex
	at  time.Time
	cur currentApp
}

func newBrowserProxy(v *vm) (*browserProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return &browserProxy{v: v, ln: ln, port: port}, nil
}

func (p *browserProxy) url() string { return "http://127.0.0.1:" + p.port }

func (p *browserProxy) allowedHost(h string) bool {
	h = strings.ToLower(h)
	return h == "127.0.0.1:"+p.port || h == "localhost:"+p.port
}

func (p *browserProxy) current(ctx context.Context) (currentApp, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.at) < time.Second {
		return p.cur, nil
	}
	cur, err := p.v.current(ctx)
	if err == nil {
		p.cur, p.at = cur, time.Now()
	}
	return cur, err
}

// swapOrigin replaces the origin of an absolute URL when it is one of from.
func swapOrigin(value, to string, from ...string) string {
	for _, f := range from {
		if value == f || strings.HasPrefix(value, f+"/") {
			return to + value[len(f):]
		}
	}
	return value
}

func (p *browserProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.allowedHost(r.Host) { // DNS rebinding
		http.Error(w, "forbidden host; use "+p.url(), http.StatusForbidden)
		return
	}
	if r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/") {
		http.Error(w, "MCP is served over stdio by trumcp, not here", http.StatusForbidden)
		return
	}
	cur, err := p.current(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	upstream := p.v.base()
	if cur.Active {
		upstream = p.v.viteBase()
	}
	target, _ := url.Parse(upstream)
	rp := &httputil.ReverseProxy{
		Transport:     p.v.http,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = target.Scheme, target.Host, target.Host
			if !cur.Active && pr.Out.URL.Path == "/" {
				pr.Out.URL.Path, pr.Out.URL.RawPath = "/applist.html", ""
			}
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
			for _, h := range []string{"Origin", "Referer"} {
				if v := pr.In.Header.Get(h); v != "" {
					pr.Out.Header.Set(h, swapOrigin(v, upstream, p.url(), "http://localhost:"+p.port))
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if l := resp.Header.Get("Location"); l != "" {
				resp.Header.Set("Location", swapOrigin(l, p.url(), p.v.base(), p.v.viteBase()))
			}
			for i, c := range resp.Header["Set-Cookie"] {
				resp.Header["Set-Cookie"][i] = stripCookieDomain(c)
			}
			if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
				resp.Header.Set("Cache-Control", "no-store") // the same URL switches target
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, asUnavailable(err).Error(), http.StatusBadGateway)
		},
	}
	rp.ServeHTTP(w, r)
}

func stripCookieDomain(c string) string {
	parts := strings.Split(c, ";")
	out := parts[:1]
	for _, p := range parts[1:] {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(p)), "domain=") {
			out = append(out, p)
		}
	}
	return strings.Join(out, ";")
}

func (p *browserProxy) describe() string {
	return fmt.Sprintf("Browser proxy: %s shows the running app while one is active, otherwise the Trustant app list. It lasts as long as this session.", p.url())
}
