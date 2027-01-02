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

// pages.go is what people see: the page Claude opens to connect (email, code,
// creation of the app, return to Claude) and the terms of use. The home page
// opens Claude with the connector filled in.

import (
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

//go:embed pages/*.html
var pageFiles embed.FS

var pages = template.Must(template.ParseFS(pageFiles, "pages/*.html"))

// The trustant.ai look: its logo and its Inter font, served from the binary
// (no remote font service).
//
//go:embed static/logo-trustant.png static/logo-trustant-ai-white.png static/InterVariable.woff2 static/tour.js static/tour
var staticFiles embed.FS

const (
	privacyURL = "/privacy"
	// The home page of the website, with its Local AI Developer Kit dialog open
	// (?buy=developer, static/js/main.js there).
	devKitURL = "https://trustant.ai/?buy=developer"
	// pricingURL is the website's pricing page, which the Pricing tab opens.
	pricingURL = "https://trustant.ai/pricing/"
)

type pageData struct {
	Title, Nonce, PrivacyURL, DevKitURL, PricingURL, Error string
	Auth                                                   *authRequest
}

func (g *Gateway) render(w http.ResponseWriter, status int, page string, d pageData) {
	d.Nonce, d.PrivacyURL, d.DevKitURL, d.PricingURL = randomToken(), privacyURL, devKitURL, pricingURL
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	// No form-action: it would also stop the redirect that ends the sign-in.
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; script-src 'self' 'nonce-"+d.Nonce+"'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Strict-Transport-Security", "max-age=31536000")
	w.WriteHeader(status)
	if err := pages.ExecuteTemplate(w, page, d); err != nil {
		log.Printf("page %s: %v", page, err)
	}
}

func (g *Gateway) errorPage(w http.ResponseWriter, status int, message string) {
	g.render(w, status, "message.html", pageData{Title: "Something went wrong", Error: message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// linkStarter is the starter a link to the home page names (/?truerp), or "":
// any other parameter, such as utm_source, is ignored.
func (g *Gateway) linkStarter(rawQuery string) string {
	for _, part := range strings.Split(rawQuery, "&") {
		if name, _, _ := strings.Cut(part, "="); slices.Contains(g.cfg.Starters, name) {
			return name
		}
	}
	return ""
}

// claudeLink opens Claude's own dialog for a new connector, filled in. The
// default starter keeps the plain address.
func (g *Gateway) claudeLink(starter string) string {
	endpoint := "/mcp"
	if starter != "" && starter != g.cfg.Starters[0] {
		endpoint += "/" + starter
	}
	return "https://claude.ai/customize/connectors?" + url.Values{"modal": {"add-custom-connector"},
		"connectorName": {"Trustant"}, "connectorUrl": {g.cfg.BaseURL + endpoint}}.Encode()
}

func (g *Gateway) registerPages(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		starter := g.linkStarter(r.URL.RawQuery)
		g.visited(r, "/, starter "+cmp.Or(starter, g.cfg.Starters[0]))
		http.Redirect(w, r, g.claudeLink(starter), http.StatusFound)
	})
	mux.HandleFunc("GET /privacy", func(w http.ResponseWriter, r *http.Request) {
		g.render(w, http.StatusOK, "privacy.html", pageData{Title: "Privacy Policy"})
	})
	mux.HandleFunc("GET /terms", func(w http.ResponseWriter, r *http.Request) {
		g.render(w, http.StatusOK, "terms.html", pageData{Title: "Terms of use"})
	})
	static := http.FileServerFS(staticFiles)
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r) // no directory listing
			return
		}
		switch path.Ext(r.URL.Path) { // the image has no MIME table
		case ".woff2":
			w.Header().Set("Content-Type", "font/woff2")
		case ".webp":
			w.Header().Set("Content-Type", "image/webp")
		}
		static.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := g.authRequestOf(w, r, r.URL.Query()); ok {
			g.visited(r, "sign-in")
			g.render(w, http.StatusOK, "connect.html", pageData{Title: "Build for FREE a Full Stack App in Claude", Auth: &q})
		}
	})
	// The users' published pages are on subdomains, the same site: these are
	// accepted from this very origin only.
	guard := http.NewCrossOriginProtection()
	post := func(path string, h http.HandlerFunc) {
		mux.Handle("POST "+path, guard.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "the form could not be read", http.StatusBadRequest)
				return
			}
			h(w, r)
		})))
	}
	post("/connect/email", g.handleEmail)
	post("/connect/code", func(w http.ResponseWriter, r *http.Request) {
		if err := g.proveLogin(r.PostForm.Get("id"), r.PostForm.Get("code"), clientAddr(r)); err != nil {
			refuse(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	post("/connect/progress", func(w http.ResponseWriter, r *http.Request) {
		step, message := g.loginStatus(r.PostForm.Get("id"))
		writeJSON(w, http.StatusOK, map[string]string{"step": step, "message": message})
	})
	post("/connect/confirm", func(w http.ResponseWriter, r *http.Request) {
		q, ok := g.authRequestOf(w, r, r.PostForm)
		if !ok {
			return
		}
		a, ok := g.endLogin(r.PostForm.Get("id"))
		if !ok {
			g.errorPage(w, http.StatusForbidden, "This page has expired. Go back to "+q.Agent()+" and connect Trustant again.")
			return
		}
		g.grantCode(w, r, q, a.Name)
	})
}

// sentence is an error as a page shows it.
func sentence(err error) string {
	msg := err.Error()
	return strings.ToUpper(msg[:1]) + msg[1:] + "."
}

func refuse(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": sentence(err)})
}

// authRequestOf validates the OAuth request of a page; false means it answered.
func (g *Gateway) authRequestOf(w http.ResponseWriter, r *http.Request, form url.Values) (authRequest, bool) {
	q, code, err := g.parseAuthRequest(form)
	if err == nil {
		return q, true
	}
	if code != "" {
		g.redirectBack(w, r, q, url.Values{"error": {code}, "error_description": {err.Error()}})
	} else {
		g.errorPage(w, http.StatusBadRequest, err.Error())
	}
	return q, false
}

// handleEmail mails the code and answers with the id the page goes on with.
func (g *Gateway) handleEmail(w http.ResponseWriter, r *http.Request) {
	if r.PostForm.Get("terms") != "yes" || r.PostForm.Get("privacy") != "yes" {
		refuse(w, errors.New("accept the terms of use and the privacy policy to continue"))
		return
	}
	starter, ok := g.starterOf(r.PostForm.Get("resource"))
	if !ok {
		refuse(w, errors.New("this address of the connector is not known: remove the connector and add it again"))
		return
	}
	id, err := g.startLogin(r.Context(), r.PostForm.Get("email"), starter, clientAddr(r))
	if err != nil {
		refuse(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}
