package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeUserAPI serves the functions and the packages of the user "oldapp".
// Entities whose name contains "stuck" cannot be deleted. The returned func
// says what is left.
func fakeUserAPI(t *testing.T, actions, packages []string) (left func() string, opsLog string) {
	t.Helper()
	opsLog = fakeAddAppTools(t)
	// ops answers with the key; deleteuser is logged with what is left by then.
	bin, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
	script := "#!/bin/sh\necho \"$*\" >> \"$OPS_LOG\"\n[ \"$2\" = kubeget ] && printf 'id:secret'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "ops"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	state := map[string][]string{"actions": actions, "packages": packages}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "id" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		kind, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/_/"), "/")
		if r.Method == http.MethodGet {
			page := []map[string]string{}
			for _, full := range state[kind] {
				if len(page) == 200 {
					break
				}
				entity := map[string]string{"namespace": "oldapp", "name": full}
				if pkg, fn, ok := strings.Cut(full, "/"); ok {
					entity = map[string]string{"namespace": "oldapp/" + pkg, "name": fn}
				}
				page = append(page, entity)
			}
			json.NewEncoder(w).Encode(page)
			return
		}
		if strings.Contains(name, "stuck") {
			w.WriteHeader(http.StatusConflict)
			return
		}
		for i, full := range state[kind] {
			if full == name {
				state[kind] = append(state[kind][:i:i], state[kind][i+1:]...)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OPS_APIHOST", srv.URL)
	return func() string { return fmt.Sprint(state["actions"], state["packages"]) }, opsLog
}

// Deleting a user also deletes its functions, or a new app with the same name
// would get them (issue #388).
func TestDeleteWhiskUserDeletesItsFunctions(t *testing.T) {
	actions := []string{"plain"}
	for i := range 250 { // more than one page
		actions = append(actions, fmt.Sprintf("v1/fn%d", i))
	}
	left, opsLog := fakeUserAPI(t, actions, []string{"v1", "empty"})
	if err := deleteWhiskUser(context.Background(), "oldapp"); err != nil {
		t.Fatal(err)
	}
	if got := left(); got != "[] []" {
		t.Fatalf("left behind: %s", got)
	}
	// The key of the user is gone with the user: it must be read before.
	log, _ := os.ReadFile(opsLog)
	want := "util kubeget whiskuser/oldapp .spec.auth\nadmin deleteuser oldapp\n"
	if string(log) != want {
		t.Fatalf("ops calls:\n%s\nwant:\n%s", log, want)
	}
}

// What cannot be deleted is reported, and stops neither the rest nor the
// deletion of the user.
func TestDeleteWhiskUserGoesOnAfterAFailure(t *testing.T) {
	left, opsLog := fakeUserAPI(t, []string{"v1/stuck", "v1/ok"}, []string{"stuckpkg", "v1"})
	err := deleteUserFunctions(context.Background(), "oldapp")
	if err == nil || !strings.Contains(err.Error(), "actions/v1/stuck: HTTP 409") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the key is in the error: %s", err)
	}
	if got := left(); got != "[v1/stuck] [stuckpkg]" {
		t.Fatalf("left behind: %s", got)
	}
	if err := deleteWhiskUser(context.Background(), "oldapp"); err != nil {
		t.Fatal(err)
	}
	if log, _ := os.ReadFile(opsLog); !strings.Contains(string(log), "admin deleteuser oldapp") {
		t.Fatalf("the user was not deleted:\n%s", log)
	}
}
