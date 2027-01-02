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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// deleteUserBox runs util/delete-user.sh, copied in a directory of its own, on a
// fake cluster: an object is a file in $BOX/objects, a call that changes
// something is a line of $BOX/calls.
type deleteUserBox struct {
	t   *testing.T
	dir string
}

func newDeleteUserBox(t *testing.T) deleteUserBox {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the gateway scripts run only on Linux")
	}
	b := deleteUserBox{t, t.TempDir()}
	script, err := os.ReadFile("../util/delete-user.sh")
	if err != nil {
		t.Fatal(err)
	}
	b.write("util/delete-user.sh", string(script))
	b.write("bin/sudo", "#!/bin/bash\nexec \"$@\"\n")
	b.write("bin/sleep", "#!/bin/bash\n")
	// The API of OpenWhisk: a file for each thing the user has.
	b.write("bin/curl", `#!/bin/bash
grep -qx 'user = "id:key"' || { echo "no credentials" >&2; exit 1; }
[ -z "$UNKNOWN" ] || { printf '{}\n401'; exit; }
url="${!#}" path="${url#http://10.0.0.1:3233/api/v1/namespaces/_/}"
case "$*" in
  *"-X DELETE"*) [ "$FAIL" != functions ] || { printf '\n500'; exit; }
    echo "$path" >>"$BOX/deleted"; rm "$BOX/whisk/$path"; printf '\n200' ;;
  *) kind="${path%%\?*}"; mkdir -p "$BOX/whisk/$kind"; cd "$BOX/whisk/$kind"
    find . -type f | sort | sed 's#^./##' | jq -Rnc '[inputs | split("/") | {namespace: (["maria1"] + .[:-1] | join("/")), name: .[-1]}]'
    printf '\n200' ;;
esac
`)
	for _, f := range []string{"rules/r", "triggers/t", "actions/hello", "actions/v1/login", "packages/v1"} {
		b.write("whisk/"+f, "")
	}
	b.write("bin/k3s", `#!/bin/bash
shift # kubectl
[ "$1 $2" != "get pv" ] || { echo "$BOX/app"; exit; }
shift 2 # -n <namespace>
call() { echo "$1" >>"$BOX/calls"; [ "$FAIL" != "$1" ] || { echo "$1 refused" >&2; exit 1; }; }
case "$*" in
  "get whisksusers -o json") cat "$BOX/list/users" ;;
  "get deployments,pvc,services,secrets "*) cat "$BOX/list/objects" ;;
  "get service controller "*) echo 10.0.0.1:3233 ;;
  "get whisksusers maria1 -o jsonpath"*) echo id:key ;;
  "get pvc trugw "*) echo pv-0 ;;
  "exec statefulset/couchdb "*) [ -z "$COUCH_DOWN" ] || exit 1; cat "$BOX/list/couchdb" ;;
  "exec pod/pg-0 "*datistemplate*) cat "$BOX/list/databases" ;;
  *delete-user*) echo "${VERSION-1}" ;;
  *"rollout status deployment u-maria1"*) exit ${BROKEN:-0} ;;
  *"rollout status"*) ;;
  "get pvc u-maria1 -o jsonpath"*) echo pv-1 ;;
  *--ignore-not-found\ -o\ name) [ "$FAIL" != api ] || exit 1; [ ! -f "$BOX/objects/$2" ] || echo "$2/x" ;;
  *spec.replicas*) echo 0 ;;
  "scale deployment u-maria1 --replicas=1") call start ;;
  "exec deployment/u-maria1 "*) call backup
    case "$ARCHIVE" in
      cut) tar -cz -C "$BOX/app" . | head -c 60 ;;
      noapp) exit 3 ;;
      empty) tar -cz -C "$BOX/app" --exclude=HEAD workspace ;;
      *) tar -cz -C "$BOX/app" workspace ;;
    esac ;;
  "delete whisksusers maria1 "*) [ ! -e "$BOX/whisk/packages/v1" ] || [ ! -e "$BOX/objects/whisksusers" ] || [ -n "$UNKNOWN" ] || { echo "functions still there" >&2; exit 1; }
    call user; rm -f "$BOX/objects/whisksusers" ;;
  "delete deployment u-maria1 "*) call container; rm -f "$BOX/objects/deployment" ;;
  "delete service,secret,pvc u-maria1 "*) call volume; rm -f "$BOX/objects/pvc" ;;
  "exec deployment/trugw-cleaner -- /trugw clean maria1") call clean ;;
  "exec deployment/trugw -- /trugw forget maria1") call forget ;;
  "get deployments,pods,"*) echo "$LEFT" ;;
  "get whisksusers,ingresses"*) echo whiskuser.openserverless.org/maria12; echo ingress/maria12-static-ingress ;;
  "get pods -l app=openserverless-postgres"*) echo pod/pg-0 ;;
  "exec pod/pg-0 "*) ;;
  *) echo "unexpected: $*" >&2; exit 1 ;;
esac
`)
	b.write("app/workspace/workspace/maria1/HEAD", "ref: refs/heads/main\n")
	for _, o := range []string{"deployment", "pvc", "whisksusers"} {
		b.write("objects/"+o, "")
	}
	return b
}

func (b deleteUserBox) write(name, content string) {
	b.t.Helper()
	p := filepath.Join(b.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0755); err != nil {
		b.t.Fatal(err)
	}
}

// run returns the output, whether it worked, and the calls made by this run.
func (b deleteUserBox) run(input string, env []string, args ...string) (string, bool, string) {
	calls := filepath.Join(b.dir, "calls")
	os.Remove(calls)
	cmd := exec.Command("bash", append([]string{filepath.Join(b.dir, "util/delete-user.sh")}, args...)...)
	cmd.Env = append(append(os.Environ(), "BOX="+b.dir, "PATH="+b.dir+"/bin:"+os.Getenv("PATH")), env...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	made, _ := os.ReadFile(calls)
	return string(out), err == nil, strings.Join(strings.Fields(string(made)), " ")
}

func (b deleteUserBox) backups() []string {
	files, _ := filepath.Glob(filepath.Join(b.dir, "backup", "users", "*"))
	return files
}

const removalSteps = "user container volume clean forget"

func TestDeleteUserBacksUpThenRemoves(t *testing.T) {
	b := newDeleteUserBox(t)
	out, ok, calls := b.run("maria1\n", nil, "maria1")
	if !ok || calls != "start backup "+removalSteps {
		t.Fatalf("calls %q\n%s", calls, out)
	}
	if got, _ := os.ReadFile(filepath.Join(b.dir, "deleted")); string(got) != "rules/r\ntriggers/t\nactions/hello\nactions/v1/login\npackages/v1\n" {
		t.Errorf("functions deleted: %q", got)
	}
	files := b.backups()
	if len(files) != 1 || !regexp.MustCompile(`^maria1-\d{8}-\d{6}\.tar\.gz$`).MatchString(filepath.Base(files[0])) {
		t.Fatalf("backups: %v", files)
	}
	if fi, err := os.Stat(files[0]); err != nil || fi.Mode().Perm() != 0600 {
		t.Errorf("the backup holds passwords: %v %v", fi.Mode(), err)
	}
}

func TestDeleteUserDeletesNothingWithoutABackup(t *testing.T) {
	for name, c := range map[string]struct {
		input string
		env   []string
		args  []string
		calls string
	}{
		"not confirmed": {"maria\n", nil, []string{"maria1"}, ""},
		"no answer":     {"", nil, []string{"maria1"}, ""},
		"old gateway":   {"", []string{"VERSION="}, []string{"maria1", "-y"}, ""},
		"API down":      {"", []string{"FAIL=api"}, []string{"maria1", "-y"}, ""},
		"bad name":      {"", nil, []string{"../maria1", "-y"}, ""},
		"tar fails":     {"", []string{"FAIL=backup"}, []string{"maria1", "-y"}, "start backup"},
		"cut short":     {"", []string{"ARCHIVE=cut"}, []string{"maria1", "-y"}, "start backup"},
		"no repository": {"", []string{"ARCHIVE=empty"}, []string{"maria1", "-y"}, "start backup"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newDeleteUserBox(t)
			out, ok, calls := b.run(c.input, c.env, c.args...)
			if ok || calls != c.calls {
				t.Errorf("calls %q\n%s", calls, out)
			}
			if files := b.backups(); len(files) != 0 {
				t.Errorf("left behind: %v", files)
			}
		})
	}
	// Not a user of the gateway: its account is not touched.
	b := newDeleteUserBox(t)
	os.Remove(filepath.Join(b.dir, "objects/deployment"))
	os.Remove(filepath.Join(b.dir, "objects/pvc"))
	if out, ok, calls := b.run("", nil, "maria1", "-y"); ok || calls != "" {
		t.Errorf("calls %q\n%s", calls, out)
	}
}

func TestDeleteUserDeletesTheFunctionsFirst(t *testing.T) {
	b := newDeleteUserBox(t)
	if out, ok, calls := b.run("", []string{"FAIL=functions"}, "maria1", "-y"); ok || calls != "start backup" || !strings.Contains(out, "again to go on") {
		t.Errorf("calls %q\n%s", calls, out)
	}
	// A user without an account in OpenWhisk has no functions.
	b = newDeleteUserBox(t)
	if out, ok, calls := b.run("", []string{"UNKNOWN=1"}, "maria1", "-y"); !ok || calls != "start backup "+removalSteps {
		t.Errorf("calls %q\n%s", calls, out)
	}
}

func TestDeleteUserGoesOnAfterAFailure(t *testing.T) {
	b := newDeleteUserBox(t)
	if out, ok, _ := b.run("", []string{"FAIL=volume"}, "maria1", "-y"); ok || !strings.Contains(out, "again to go on") {
		t.Fatal(out)
	}
	out, ok, calls := b.run("", nil, "maria1", "-y")
	if !ok || calls != removalSteps || len(b.backups()) != 1 {
		t.Errorf("calls %q, backups %v\n%s", calls, b.backups(), out)
	}
	if out, ok, _ := b.run("", []string{"LEFT=secret/u-maria1"}, "maria1", "-y"); ok || !strings.Contains(out, "still there: secret/u-maria1") {
		t.Error(out)
	}
}

// The user was already deleted, with kubectl for instance: what is left goes.
func TestDeleteUserRemovesTheLeftoversOfADeletedUser(t *testing.T) {
	for name, c := range map[string]struct {
		gone    []string
		env     []string
		calls   string
		backups int
	}{
		"container there":         {[]string{"whisksusers"}, nil, "start backup " + removalSteps, 1},
		"volume only":             {[]string{"whisksusers", "deployment"}, nil, removalSteps, 1},
		"container does not run":  {[]string{"whisksusers"}, []string{"BROKEN=1"}, "start " + removalSteps, 1},
		"no app was ever made":    {[]string{"whisksusers"}, []string{"ARCHIVE=noapp"}, "start backup " + removalSteps, 0},
		"CouchDB or account only": {[]string{"whisksusers", "deployment", "pvc"}, nil, removalSteps, 0},
	} {
		t.Run(name, func(t *testing.T) {
			b := newDeleteUserBox(t)
			for _, o := range c.gone {
				os.Remove(filepath.Join(b.dir, "objects", o))
			}
			out, ok, calls := b.run("", c.env, "maria1", "-y")
			if !ok || calls != c.calls || len(b.backups()) != c.backups || !strings.Contains(out, "already gone") {
				t.Errorf("calls %q, backups %v\n%s", calls, b.backups(), out)
			}
		})
	}
}

func TestDeleteUserListsUsersAndLeftovers(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not available")
	}
	b := newDeleteUserBox(t)
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	b.write("list/users", `{"items":[{"metadata":{"name":"maria1","creationTimestamp":"`+ago(50*time.Hour)+`"}},
		{"metadata":{"name":"bobby1","creationTimestamp":"`+ago(125*time.Minute)+`"}}]}`)
	object := func(kind, user string, replicas string) string {
		return `{"kind":"` + kind + `","metadata":{"labels":{"trustant.ai/user":"` + user + `"}},"spec":{"replicas":` + replicas + `}}`
	}
	b.write("list/objects", `{"items":[`+strings.Join([]string{object("Deployment", "maria1", "0"), object("Deployment", "bobby1", "1"),
		object("Deployment", "gianni1", "0"), object("PersistentVolumeClaim", "gianni1", "null")}, ",")+`]}`)
	b.write("app/state.json", `{"accounts":{"maria1":{"name":"maria1","state":"active"},"gianni1":{"name":"gianni1","state":"active"},
		"resting1":{"name":"resting1","state":"removing"}}}`)
	b.write("list/couchdb", "maria1 functions\ngianni1 functions\nopenserverless functions\nwhisk.system functions\nluigi12 reserved-name\n")
	b.write("list/databases", "postgres database\nopenserverless database\nmaria1 database\npaolo12 database\npaolo12 database\n")

	out, ok, calls := b.run("", nil)
	if !ok || calls != "" {
		t.Fatalf("calls %q\n%s", calls, out)
	}
	users, left, _ := strings.Cut(out, "Removed, but with leftovers")
	for _, want := range []string{`(?m)^maria1 .* 2d 2h +asleep$`, `(?m)^bobby1 .* 2h 5m +running$`} {
		if !regexp.MustCompile(want).MatchString(users) {
			t.Errorf("no %s in\n%s", want, users)
		}
	}
	_, left, _ = strings.Cut(left, "\n")
	want := "gianni1               container, volume, account, functions\nluigi12               reserved-name\npaolo12               database\n"
	if left != want {
		t.Errorf("leftovers\n%s\nwant\n%s", left, want)
	}
	// A list that could not be read is not an empty one.
	if out, ok, _ := b.run("", []string{"COUCH_DOWN=1"}); ok || strings.Contains(out, "No removed user") {
		t.Error(out)
	}
}
