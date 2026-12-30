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
	b.write("bin/k3s", `#!/bin/bash
shift # kubectl
[ "$1 $2" != "get pv" ] || { echo "$BOX/app"; exit; }
shift 2 # -n <namespace>
call() { echo "$1" >>"$BOX/calls"; [ "$FAIL" != "$1" ] || { echo "$1 refused" >&2; exit 1; }; }
case "$*" in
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
  "delete whisksuser maria1 "*) call user; rm -f "$BOX/objects/whisksuser" ;;
  "delete deployment u-maria1 "*) call container; rm -f "$BOX/objects/deployment" ;;
  "delete service,secret,pvc u-maria1 "*) call volume; rm -f "$BOX/objects/pvc" ;;
  "exec deployment/trugw-cleaner -- /trugw clean maria1") call clean ;;
  "exec deployment/trugw -- /trugw forget maria1") call forget ;;
  "get deployments,pods,"*) echo "$LEFT" ;;
  "get whisksusers,ingresses"*) echo whisksuser/maria12; echo ingress/maria12-static-ingress ;;
  "get pods -l app=openserverless-postgres"*) echo pod/pg-0 ;;
  "exec pod/pg-0 "*) ;;
  *) echo "unexpected: $*" >&2; exit 1 ;;
esac
`)
	b.write("app/workspace/workspace/maria1/HEAD", "ref: refs/heads/main\n")
	for _, o := range []string{"deployment", "pvc", "whisksuser"} {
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
	files, _ := filepath.Glob(filepath.Join(b.dir, "backup", "*"))
	return files
}

const removalSteps = "user container volume clean forget"

func TestDeleteUserBacksUpThenRemoves(t *testing.T) {
	b := newDeleteUserBox(t)
	out, ok, calls := b.run("maria1\n", nil, "maria1")
	if !ok || calls != "start backup "+removalSteps {
		t.Fatalf("calls %q\n%s", calls, out)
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
		"container there":         {[]string{"whisksuser"}, nil, "start backup " + removalSteps, 1},
		"volume only":             {[]string{"whisksuser", "deployment"}, nil, removalSteps, 1},
		"container does not run":  {[]string{"whisksuser"}, []string{"BROKEN=1"}, "start " + removalSteps, 1},
		"no app was ever made":    {[]string{"whisksuser"}, []string{"ARCHIVE=noapp"}, "start backup " + removalSteps, 0},
		"CouchDB or account only": {[]string{"whisksuser", "deployment", "pvc"}, nil, removalSteps, 0},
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
