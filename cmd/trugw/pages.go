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

// pages.go is what people see: the registration form, made to be embedded in
// trustant.ai with an iframe, and the terms of use.

import (
	"embed"
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"strings"
)

//go:embed pages/*.html
var pageFiles embed.FS

var pages = template.Must(template.ParseFS(pageFiles, "pages/*.html"))

// The trustant.ai look: its logo and its Inter font, served from the binary
// (no remote font service).
//
//go:embed static/logo-trustant.png static/InterVariable.woff2
var staticFiles embed.FS

const (
	privacyURL = "https://nuvolaris.io/privacy"
	// The home page of the website, with its Local AI Developer Kit dialog open
	// (?buy=developer, static/js/main.js there).
	devKitURL = "https://trustant.ai/?buy=developer"
)

type pageData struct {
	Title, Nonce, PrivacyURL, DevKitURL string
}

// render writes a page. frames are the sites that may embed it.
func (g *Gateway) render(w http.ResponseWriter, page, title, frames string) {
	d := pageData{Title: title, Nonce: randomToken(), PrivacyURL: privacyURL, DevKitURL: devKitURL}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors "+frames+"; script-src 'nonce-"+d.Nonce+"'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Strict-Transport-Security", "max-age=31536000")
	if err := pages.ExecuteTemplate(w, page, d); err != nil {
		log.Printf("page %s: %v", page, err)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (g *Gateway) registerPages(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		g.render(w, "home.html", "Try Building Full-Stack in Claude", g.cfg.FrameAncestors)
	})
	mux.HandleFunc("GET /terms", func(w http.ResponseWriter, r *http.Request) {
		g.render(w, "terms.html", "Terms of use", "'none'")
	})
	static := http.FileServerFS(staticFiles)
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r) // no directory listing
			return
		}
		if strings.HasSuffix(r.URL.Path, ".woff2") {
			w.Header().Set("Content-Type", "font/woff2")
		}
		static.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /progress", func(w http.ResponseWriter, r *http.Request) {
		step, message := g.jobStatus(r.FormValue("id"))
		writeJSON(w, http.StatusOK, map[string]string{"step": step, "message": message})
	})
	// The users' published pages are on subdomains, the same site: the form is
	// accepted from this very origin only.
	mux.Handle("POST /register", http.NewCrossOriginProtection().Handler(http.HandlerFunc(g.handleRegister)))
}

// handleRegister answers with the id the page follows the creation with.
func (g *Gateway) handleRegister(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The form could not be read."})
		return
	}
	if r.PostForm.Get("terms") != "yes" || r.PostForm.Get("privacy") != "yes" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Accept the terms of use and the privacy policy to continue."})
		return
	}
	id, err := g.register(r.PostForm.Get("email"), clientAddr(r))
	if err != nil {
		msg := err.Error()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": strings.ToUpper(msg[:1]) + msg[1:] + "."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}
