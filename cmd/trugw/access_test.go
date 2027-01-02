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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func cymru(_ context.Context, name string) ([]string, error) {
	txt := map[string]string{
		"8.8.8.8.origin.asn.cymru.com.": "15169 | 8.8.8.0/24 | US | arin | 2023-12-28",
		"0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.6.8.4.1.0.0.2.origin6.asn.cymru.com.": "15169 64500 | 2001:4860::/32 | US | arin | 2005-03-14",
		"AS15169.asn.cymru.com.": "15169 | US | arin | 2000-03-30 | GOOGLE - Google LLC, US",
	}[name]
	if txt == "" {
		return nil, errors.New("no such host")
	}
	return []string{txt}, nil
}

func TestOrganization(t *testing.T) {
	for addr, want := range map[string]string{
		"8.8.8.8": "GOOGLE - Google LLC, US", "2001:4860::": "GOOGLE - Google LLC, US", "9.9.9.9": "", "": "",
	} {
		if got := organization(context.Background(), cymru, addr); got != want {
			t.Errorf("%q: %q", addr, got)
		}
	}
}

func TestAccessNotification(t *testing.T) {
	var mu sync.Mutex
	var got []string
	room := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input string }
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		got = append(got, body.Input)
	}))
	defer room.Close()
	e := newEnv(t)
	e.g.cfg.NotifyURL = room.URL
	e.g.lookupTXT = cymru
	// do is a request from an address; it gives the messages it caused.
	do := func(method, path, addr, agent, token, body string) []string {
		t.Helper()
		got = nil
		req := httptest.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-Forwarded-For", addr)
		req.Header.Set("User-Agent", agent)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		e.g.handler().ServeHTTP(httptest.NewRecorder(), req)
		e.g.work.Wait()
		return got
	}
	visit := func(path, addr string) []string { t.Helper(); return do("GET", path, addr, "Firefox", "", "") }

	want := "Trustant access\nPage: /, starter truerp\nHost: try.example.com\nIP: 8.8.8.8\nOrganization: GOOGLE - Google LLC, US\nBrowser: Firefox"
	if m := visit("/?truerp", "8.8.8.8"); len(m) != 1 || m[0] != want {
		t.Fatalf("%q", m)
	}
	signin := "/oauth/authorize?" + e.authForm().Encode()
	if m := append(visit("/", "8.8.8.8"), visit(signin, "8.8.8.8")...); len(m) != 0 {
		t.Errorf("once an hour for each address: %q", m)
	}
	if m := visit(signin, "9.9.9.9"); len(m) != 1 || !strings.Contains(m[0], "Page: sign-in\n") || !strings.Contains(m[0], "Organization: unknown\n") {
		t.Errorf("%q", m)
	}
	if m := append(do("HEAD", "/", "1.1.1.1", "Firefox", "", ""), do("GET", "/", "1.1.1.1", "Googlebot/2.1", "", "")...); len(m) != 0 {
		t.Errorf("neither HEAD nor crawlers: %q", m)
	}

	e.account("maria1")
	tk := e.tokens("maria1").Access
	connect := func() []string { t.Helper(); return do("POST", "/mcp", "8.8.8.8", "Claude", tk, initialize) }
	if m := connect(); len(m) != 1 || !strings.Contains(m[0], "Agent of: maria1\n") {
		t.Errorf("%q", m)
	}
	if m := connect(); len(m) != 0 {
		t.Errorf("once an hour for each user: %q", m)
	}

	e.clock.add(time.Hour)
	n := 0
	for i := range accessesPerHour + 5 {
		n += len(visit("/", fmt.Sprintf("8.8.4.%d", i+1)))
	}
	if n != accessesPerHour {
		t.Errorf("%d messages in an hour", n)
	}
}
