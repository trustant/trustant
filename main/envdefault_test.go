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

// The defaults of .env.dist, NAME=?value (issue #384).

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func readDist(t *testing.T, workbench string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(workbench, ".env.dist"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func strp(s string) *string { return &s }

func TestParseEnvDistDefaults(t *testing.T) {
	for line, want := range map[string]EnvBinding{
		"A=?hello":               {Name: "A", HasDefault: true, Default: "hello"},
		"export A=? b=c #d ? ":   {Name: "A", HasDefault: true, Default: "b=c #d ?"},
		`A=?"quoted value"`:      {Name: "A", HasDefault: true, Default: "quoted value"},
		`A=?say "hi"`:            {Name: "A", HasDefault: true, Default: `say "hi"`},
		"A=?":                    {Name: "A", HasDefault: true},
		"A=":                     {Name: "A"},
		"A=*__DB":                {Name: "A", Pattern: "*__DB"},
		"A=?${{OTHER__SECRET}}":  {Name: "A"}, // an import to confirm, never a default
		"A=?x ${{NOT_A_REF}} y ": {Name: "A", HasDefault: true, Default: "x ${{NOT_A_REF}} y"},
	} {
		if got, ok := parseEnvDistLine(line); !ok || got != want {
			t.Errorf("%q: %+v, want %+v", line, got, want)
		}
	}
	for _, value := range []string{"", "x", `"both"`, `'one'`, `"`, "a=b", "?", "# no comment"} {
		b := EnvBinding{Name: "A", HasDefault: true, Default: value}
		if got, _ := parseEnvDistLine(b.line()); got != b {
			t.Errorf("%q written as %q reads back as %+v", value, b.line(), got)
		}
	}
}

// Starting an app gives its variables their defaults and asks nothing; a value
// already there stays, also when the default changes.
func TestDefaultsInitializeTheApp(t *testing.T) {
	wb := bindTestApp(t, map[string]string{"KEPT": "mine"}, map[string]string{"GREETING": "from the pool"},
		"GREETING=?hello\nKEPT=?other\nOPTIONAL=?\nOPS_USER=?evil\n")
	if pending, err := pendingImports("demo"); err != nil || len(pending) != 0 {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	if err := initEnvDefaults("demo"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadWorkspaceConfig()
	if dev := cfg.Apps["demo"].Development; dev["GREETING"] != "hello" || dev["KEPT"] != "mine" || len(dev) != 2 {
		t.Errorf("development: %v", dev)
	}
	if cfg.Apps["demo"].Password != "p" {
		t.Error("the password was lost")
	}
	if err := generateAppEnvFiles("demo"); err != nil {
		t.Fatal(err)
	}
	env := parseEnvFile(filepath.Join(wb, ".env"))
	if v, there := env["OPTIONAL"]; env["GREETING"] != "hello" || env["KEPT"] != "mine" || env["OPS_USER"] != "demo" || !there || v != "" {
		t.Errorf(".env: %v", env)
	}
	os.WriteFile(filepath.Join(wb, ".env.dist"), []byte("GREETING=?changed\n"), 0644)
	initEnvDefaults("demo")
	if cfg, _ := loadWorkspaceConfig(); cfg.Apps["demo"].Development["GREETING"] != "hello" {
		t.Error("a new default must not replace the value")
	}
}

// A cloned app must not take a shared secret through its default.
func TestDefaultCannotTakeASharedVariable(t *testing.T) {
	bindTestApp(t, nil, map[string]string{"BILLING__DB": "secret"}, "X=?${{BILLING__DB}}\n")
	if err := initEnvDefaults("demo"); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := loadWorkspaceConfig(); len(cfg.Apps["demo"].Development) != 0 {
		t.Errorf("development: %v", cfg.Apps["demo"].Development)
	}
	if pending, _ := pendingImports("demo"); len(pending) != 1 || pending[0].Value != "" {
		t.Errorf("it must be asked for: %+v", pending)
	}
}

// Publishing asks for the production value, with the default typed in.
func TestDefaultIsPendingInProduction(t *testing.T) {
	cfg := productionTestConfig(map[string]string{"GREETING": "dev value"}, map[string]string{"OPS_APIHOST": "https://openserverless.dev"})
	setupProductionApp(t, cfg, "GREETING=?hello\nOPTIONAL=?\n")
	pending := pendingProductionImports(cfg, "demoapp", "https://openserverless.dev")
	if len(pending) != 1 || pending[0].Name != "GREETING" || pending[0].Default != "hello" || pending[0].Value != "" {
		t.Fatalf("pending: %+v", pending)
	}
	if err := generateAppEnvFiles("demoapp"); err != nil {
		t.Fatal(err)
	}
	if v := parseEnvFile(filepath.Join(WorkbenchDir, "demoapp", ".env.production"))["GREETING"]; v != "" {
		t.Errorf("unconfirmed, yet in .env.production: %q", v)
	}
	if err := applyImportChoices("demoapp", nil, map[string]string{"GREETING": "hello"}, true, "https://openserverless.dev"); err != nil {
		t.Fatal(err)
	}
	saved, _ := loadTrustantConfig()
	if pending := pendingProductionImports(saved, "demoapp", "https://openserverless.dev"); len(pending) != 0 {
		t.Errorf("still pending: %+v", pending)
	}
}

// The Env form writes the defaults in .env.dist, touching no other line, and
// commits it.
func TestEnvFormSavesDefaults(t *testing.T) {
	const imports = "# what the app needs\nDB=*__POSTGRESDB\n\n"
	wb := bindTestApp(t, map[string]string{"OLD": "1"}, nil, imports+"GONE=?x\nCHANGED=?before\nOPTIONAL=?\n")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = wb
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return string(out)
	}
	git("init", "-q", ".")
	git("config", "user.name", "t")
	git("config", "user.email", "t@example.com")
	git("add", ".env.dist")
	git("commit", "-qm", "first")

	save := func(vars ...EnvVar) error { _, err := saveAppEnvVars("demo", vars); return err }
	db, optional := EnvVar{Name: "DB"}, EnvVar{Name: "OPTIONAL", DefaultValue: strp("")}
	if err := save(db, optional, EnvVar{Name: "OLD", DevValue: "1"}, EnvVar{Name: "CHANGED", DevValue: "mine", DefaultValue: strp("after")},
		EnvVar{Name: "FRESH", DefaultValue: strp(" a=b ")}); err != nil {
		t.Fatal(err)
	}
	const want = imports + "CHANGED=?after\nOPTIONAL=?\nFRESH=?a=b\n"
	if got := readDist(t, wb); got != want {
		t.Errorf(".env.dist:\n%s", got)
	}
	if got := git("show", "HEAD:.env.dist"); got != want {
		t.Errorf("not committed:\n%s", got)
	}
	cfg, _ := loadWorkspaceConfig()
	if dev := cfg.Apps["demo"].Development; dev["FRESH"] != "a=b" || dev["CHANGED"] != "mine" || dev["OLD"] != "1" || len(dev) != 3 {
		t.Errorf("development: %v", dev)
	}

	// The form shows them, as the app's own variables.
	shown, err := appEnvConfig("demo")
	if err != nil || !shown.DefaultsEditable {
		t.Fatalf("%+v %v", shown, err)
	}
	for _, v := range shown.Vars {
		switch v.Name {
		case "FRESH", "CHANGED", "OPTIONAL":
			if v.DefaultValue == nil || v.Imported {
				t.Errorf("%+v", v)
			}
		case "DB", "OLD":
			if v.DefaultValue != nil || v.Imported != (v.Name == "DB") {
				t.Errorf("%+v", v)
			}
		}
	}

	// A client that knows nothing of defaults changes none of them.
	old := []EnvVar{db, {Name: "OPTIONAL"}, {Name: "OLD", DevValue: "1"}, {Name: "CHANGED", DevValue: "2"}, {Name: "FRESH", DevValue: "3"}}
	if err := save(old...); err != nil || readDist(t, wb) != want {
		t.Errorf("%v\n%s", err, readDist(t, wb))
	}

	// A bad row writes nothing at all.
	for name, bad := range map[string]EnvVar{
		"imported":      {Name: "DB", DefaultValue: strp("x")},
		"shared":        {Name: "NEW", DefaultValue: strp("${{A__B}}")},
		"one line":      {Name: "NEW", DefaultValue: strp("a\nEVIL=?b")},
		"variable name": {Name: "NOT GOOD", DefaultValue: strp("x")},
		"has no value":  {Name: "NEW", DefaultValue: strp("")},
	} {
		if err := save(append(old[1:], bad, EnvVar{Name: "GOOD", DefaultValue: strp("x")})...); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
		if readDist(t, wb) != want {
			t.Fatalf("%s: a refused save wrote .env.dist", name)
		}
	}

	// Emptied, or its row deleted: the line goes away, the value stays or not.
	if err := save(db, optional, EnvVar{Name: "CHANGED", DevValue: "2", DefaultValue: strp("")}); err != nil {
		t.Fatal(err)
	}
	if got := readDist(t, wb); got != imports+"OPTIONAL=?\n" {
		t.Errorf(".env.dist:\n%s", got)
	}

	// The Import tab does not list them and does not delete them.
	if err := saveImportBindings("demo", []EnvBinding{{Name: "DB", Pattern: "*__X"}}); err != nil {
		t.Fatal(err)
	}
	if got := readDist(t, wb); got != "OPTIONAL=?\nDB=*__X\n" {
		t.Errorf("after the Import tab:\n%s", got)
	}
	for _, b := range []EnvBinding{{Name: "OPTIONAL"}, {Name: "Z", Pattern: "?x"}} {
		if err := saveImportBindings("demo", []EnvBinding{b}); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
}

// An app never launched has nowhere to write a default: the save says so and
// stores nothing.
func TestDefaultNeedsACheckout(t *testing.T) {
	wb := bindTestApp(t, nil, nil, "")
	os.RemoveAll(wb)
	if _, err := saveAppEnvVars("demo", []EnvVar{{Name: "A", DevValue: "1", DefaultValue: strp("x")}}); err == nil || !strings.Contains(err.Error(), "launch it once") {
		t.Errorf("%v", err)
	}
	if cfg, _ := loadWorkspaceConfig(); len(cfg.Apps["demo"].Development) != 0 {
		t.Errorf("stored: %v", cfg.Apps["demo"].Development)
	}
	if _, err := saveAppEnvVars("demo", []EnvVar{{Name: "A", DevValue: "1"}}); err != nil {
		t.Errorf("a value alone can be saved: %v", err)
	}
}

// The launch, the MCP init and the hosted init all prepare the workbench here:
// a repository with defaults starts with no question.
func TestPrepareWorkbenchTakesTheDefaults(t *testing.T) {
	root := t.TempDir()
	savedWS, savedWB := WorkspaceDir, WorkbenchDir
	WorkspaceDir, WorkbenchDir = filepath.Join(root, "ws"), filepath.Join(root, "wb")
	t.Cleanup(func() { WorkspaceDir, WorkbenchDir = savedWS, savedWB })
	src := filepath.Join(WorkspaceDir, "workspace", "demo")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(src, ".env.dist"), []byte("GREETING=?hello\n"), 0644)
	for _, args := range [][]string{{"init", "-q", "."}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = src
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	saveWorkspaceConfig(&trustantConfig{Apps: map[string]*AppConfig{"demo": {Password: "p"}}})
	for _, pass := range []string{"new checkout", "reused"} {
		if _, _, err := prepareWorkbench("demo", func(int, string) {}); err != nil {
			t.Fatalf("%s: %v", pass, err)
		}
		if v := parseEnvFile(filepath.Join(WorkbenchDir, "demo", ".env"))["GREETING"]; v != "hello" {
			t.Errorf("%s: .env has %q", pass, v)
		}
		cfg, _ := loadWorkspaceConfig()
		if cfg.Apps["demo"].Development["GREETING"] != "hello" {
			t.Errorf("%s: not in the configuration", pass)
		}
		cfg.Apps["demo"].Development = nil // the reused checkout initializes too
		saveWorkspaceConfig(cfg)
	}
}
