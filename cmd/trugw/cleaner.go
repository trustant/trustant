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

// cleaner.go is "trugw cleaner", an internal service in the namespace of
// OpenServerless. Deleting a WhiskUser leaves its functions, its activations and
// a tombstone of its subject in CouchDB, and OpenServerless then refuses the
// name for ever (namespace_guard.py). The cleaner purges them. It is apart from
// the gateway so that the CouchDB credentials stay out of a public server.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const dbPrefix = "openserverless_" // couchdb_util.py

type cleaner struct {
	couch, user, password string
	exists                func(ctx context.Context, name string) (bool, error)
	client                *http.Client
}

func newCleaner(getenv func(string) string) (*cleaner, error) {
	c := &cleaner{couch: "http://couchdb:5984", user: getenv("COUCHDB_USER"), password: getenv("COUCHDB_PASSWORD"),
		client: &http.Client{Timeout: time.Minute}}
	if v := getenv("COUCHDB_URL"); v != "" {
		c.couch = strings.TrimRight(v, "/")
	}
	if c.user == "" || c.password == "" {
		return nil, errors.New("COUCHDB_USER or COUCHDB_PASSWORD is not set")
	}
	namespace := getenv("OPS_NAMESPACE")
	if namespace == "" {
		namespace = "openserverless"
	}
	k, err := newKubeCluster(Config{OpsNamespace: namespace})
	if err != nil {
		return nil, err
	}
	c.exists = k.UserExists
	return c, nil
}

func (c *cleaner) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("POST /clean/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !namePattern.MatchString(name) || reservedNames[name] {
			http.Error(w, "not a user name", http.StatusBadRequest)
			return
		}
		if exists, err := c.exists(r.Context(), name); err != nil {
			log.Printf("looking up %s: %v", name, err)
			http.Error(w, "cannot look up the user", http.StatusBadGateway)
			return
		} else if exists {
			http.Error(w, "the user still exists", http.StatusConflict)
			return
		}
		n, err := c.clean(r.Context(), name)
		if err != nil {
			log.Printf("cleaning %s: %v", name, err)
			http.Error(w, "CouchDB failed", http.StatusBadGateway)
			return
		}
		if n > 0 {
			log.Printf("cleaned %s: %d documents", name, n)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// cleanRemoved is clean for a user that is no longer there.
func (c *cleaner) cleanRemoved(ctx context.Context, name string) (int, error) {
	if exists, err := c.exists(ctx, name); err != nil {
		return 0, fmt.Errorf("looking up %s: %w", name, err)
	} else if exists {
		return 0, errUserExists
	}
	return c.clean(ctx, name)
}

// clean purges the entities called <name>/..., then the subject: while it is
// there OpenServerless refuses the name.
func (c *cleaner) clean(ctx context.Context, name string) (int, error) {
	total := 0
	// '0' follows '/': the range is exactly what starts with "<name>/".
	entities := url.Values{"startkey": {quote(name + "/")}, "endkey": {quote(name + "0")}, "inclusive_end": {"false"}, "limit": {"100"}}
	for _, step := range []struct {
		db    string
		query url.Values
	}{{dbPrefix + "whisks", entities}, {dbPrefix + "activations", entities}, {dbPrefix + "subjects", url.Values{"keys": {"[" + quote(name) + "]"}}}} {
		for last := ""; ; {
			docs, err := c.rows(ctx, step.db, step.query)
			if err != nil {
				return total, err
			}
			if len(docs) == 0 {
				break
			}
			// The same documents again: the purge does nothing.
			now := fmt.Sprint(docs)
			if now == last {
				return total, fmt.Errorf("%s: %d documents cannot be purged", step.db, len(docs))
			}
			last = now
			if err := c.couchdb(ctx, http.MethodPost, "/"+step.db+"/_purge", docs, nil); err != nil {
				return total, err
			}
			total += len(docs)
		}
	}
	return total, nil
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

// rows are the revisions of the documents, as _purge wants them. A deleted one
// asked by key has a row too.
func (c *cleaner) rows(ctx context.Context, db string, query url.Values) (map[string][]string, error) {
	var answer struct {
		Rows *[]struct {
			ID, Error string
			Value     struct{ Rev string }
		}
	}
	if err := c.couchdb(ctx, http.MethodGet, "/"+db+"/_all_docs?"+query.Encode(), nil, &answer); err != nil {
		return nil, err
	}
	if answer.Rows == nil {
		return nil, fmt.Errorf("%s: no rows in the answer", db)
	}
	docs := map[string][]string{}
	for _, r := range *answer.Rows {
		if r.Error == "not_found" {
			continue
		}
		if r.Error != "" || r.ID == "" || r.Value.Rev == "" {
			return nil, fmt.Errorf("%s: unexpected row %+v", db, r)
		}
		docs[r.ID] = []string{r.Value.Rev}
	}
	return docs, nil
}

func (c *cleaner) couchdb(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.couch+path, reader)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.user, c.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("couchdb: %s %d %s", strings.SplitN(path, "?", 2)[0], resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
