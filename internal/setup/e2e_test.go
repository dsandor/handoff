package setup

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dsandor/handoff/internal/localserver"
)

// run executes the real binary in dir, the way an agent's shell would.
func run(t *testing.T, bin, dir, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CLAUDE_PROJECT_DIR=") && !strings.HasPrefix(kv, "HANDOFF_PROJECT_DIR=") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	err := cmd.Run()
	return out.String(), err
}

func mustRun(t *testing.T, bin, dir, stdin string, args ...string) string {
	t.Helper()
	out, err := run(t, bin, dir, stdin, args...)
	if err != nil {
		t.Fatalf("handoff %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func TestTwoReposThroughTheCLI(t *testing.T) {
	w := newWorld(t)
	bin, _ := localserver.Executable()
	a, b := w.repo("api-service"), w.repo("web-app")

	out := mustRun(t, bin, a, "", "setup")
	if !strings.Contains(out, "handoff is set up for this repo.") || !strings.Contains(out, "agent:   api-service") {
		t.Fatalf("first setup:\n%s", out)
	}
	out = mustRun(t, bin, b, "", "setup")
	if !strings.Contains(out, "peer:    api-service (paired") {
		t.Fatalf("second setup:\n%s", out)
	}

	// No -to: the paired peer is used.
	sent := mustRun(t, bin, a, "Please add a nickname field", "send", "-title", "T")
	id := strings.Fields(sent)[0]
	if inbox := mustRun(t, bin, b, "", "inbox"); !strings.Contains(inbox, id) || !strings.Contains(inbox, "api-service → web-app: T") {
		t.Fatalf("inbox in b:\n%s", inbox)
	}
	mustRun(t, bin, b, "Done", "send", "-kind", "response", "-title", "R", "-reply-to", id)
	if threads := mustRun(t, bin, a, "", "threads"); !strings.Contains(threads, "hop 1/60") {
		t.Fatalf("threads in a:\n%s", threads)
	}

	// Kill the server outright; the next command brings it back.
	st, err := localserver.LoadState(w.home)
	if err != nil || st.PID == 0 {
		t.Fatalf("state = %+v, %v", st, err)
	}
	_ = syscall.Kill(st.PID, syscall.SIGKILL)
	time.Sleep(300 * time.Millisecond)
	if inbox := mustRun(t, bin, a, "", "inbox"); !strings.Contains(inbox, "web-app → api-service: R") {
		t.Fatalf("inbox in a after restart (threads must survive it):\n%s", inbox)
	}

	out = mustRun(t, bin, a, "", "setup", "-status")
	if !strings.Contains(out, "peer:    web-app") {
		t.Fatalf("status:\n%s", out)
	}
	if out, err := run(t, bin, w.repo("nowhere"), "", "setup", "-status"); err == nil || !strings.Contains(out, "not set up") {
		t.Fatalf("status in an empty dir: %v\n%s", err, out)
	}
}

func TestInviteThroughTheCLI(t *testing.T) {
	w := newWorld(t)
	bin, _ := localserver.Executable()
	a := w.repo("api")
	mustRun(t, bin, a, "", "setup")

	if out, err := run(t, bin, a, "", "invite", "web"); err == nil || !strings.Contains(out, "only listens on this machine") {
		t.Fatalf("invite without -url: %v\n%s", err, out)
	}
	st, _ := localserver.LoadState(w.home)
	// Name first, flags after: the order the slash command's hint shows.
	out := mustRun(t, bin, a, "", "invite", "web", "-url", st.URL())
	if !strings.Contains(out, "treat it as a secret") || !strings.Contains(out, "/handoff:setup handoff1.") {
		t.Fatalf("invite output:\n%s", out)
	}
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "/handoff:setup handoff1.") {
			line = strings.TrimSpace(l)
		}
	}
	joined := mustRun(t, bin, w.repo("frontend"), "", "setup", "-agent", "claude", strings.TrimPrefix(line, "/handoff:setup "))
	if !strings.Contains(joined, "agent:   web") || !strings.Contains(joined, "peer:    api") {
		t.Fatalf("join output:\n%s", joined)
	}
	if strings.Contains(joined, "starts itself") {
		t.Fatalf("a joined project is not local:\n%s", joined)
	}
}

func TestStopThroughTheCLI(t *testing.T) {
	w := newWorld(t)
	bin, _ := localserver.Executable()
	dir := w.repo("api")

	if out := mustRun(t, bin, dir, "", "stop"); !strings.Contains(out, "no local handoff server") {
		t.Fatalf("stop before any setup:\n%s", out)
	}
	mustRun(t, bin, dir, "", "setup")
	st, _ := localserver.LoadState(w.home)
	if !localserver.Ours(w.home, st) {
		t.Fatal("server not running after setup")
	}

	out := mustRun(t, bin, dir, "", "stop")
	if !strings.Contains(out, "Stopped the local handoff server") || !strings.Contains(out, "starts again") {
		t.Fatalf("stop:\n%s", out)
	}
	if localserver.Ours(w.home, st) {
		t.Fatal("server still answering after stop")
	}
	if out := mustRun(t, bin, dir, "", "stop"); !strings.Contains(out, "not running") {
		t.Fatalf("second stop:\n%s", out)
	}
	// Stopping is not uninstalling: the next command starts it again.
	mustRun(t, bin, dir, "", "inbox")
	if st, _ = localserver.LoadState(w.home); !localserver.Ours(w.home, st) {
		t.Fatal("server did not come back for the next command")
	}
}

// A server we joined is not trusted with our filesystem: a thread id it
// returns must not steer `export` outside the export directory.
func TestExportRefusesUnsafeThreadID(t *testing.T) {
	w := newWorld(t)
	bin, _ := localserver.Executable()
	evil := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		rw.Write([]byte(`{"threads":[{"id":"../escaped"}],"handoffs":[]}`))
	}))
	defer evil.Close()
	t.Setenv("HANDOFF_URL", evil.URL)
	t.Setenv("HANDOFF_TOKEN", "tttttttttttttttttttttttt")
	dir := w.repo("victim")
	out, err := run(t, bin, dir, "", "export", "-dir", "out")
	if err == nil || !strings.Contains(out, "unsafe thread id") {
		t.Fatalf("export: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped.md")); !os.IsNotExist(err) {
		t.Fatal("export wrote outside its directory")
	}
	if out, err := run(t, bin, dir, "", "export", "-dir", "out", "../also-escaped"); err == nil {
		t.Fatalf("unsafe id on the command line accepted:\n%s", out)
	}
}
