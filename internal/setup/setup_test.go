package setup

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/localserver"
	"github.com/dsandor/handoff/internal/testbin"
)

func TestMain(m *testing.M) {
	bin, cleanup, err := testbin.Build()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	localserver.Executable = func() (string, error) { return bin, nil }
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// world is a fresh machine: its own state directory and a place for repos.
type world struct {
	t    *testing.T
	home string
	root string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, home: filepath.Join(base, "home"), root: filepath.Join(base, "src")}
	t.Setenv("HANDOFF_HOME", w.home)
	for _, k := range []string{"HANDOFF_URL", "HANDOFF_TOKEN", "HANDOFF_PEER"} {
		t.Setenv(k, "")
	}
	t.Cleanup(func() { _ = localserver.Stop(w.home) })
	return w
}

func (w *world) repo(parts ...string) string {
	w.t.Helper()
	dir := filepath.Join(append([]string{w.root}, parts...)...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	return dir
}

func (w *world) local(o Options) Result {
	w.t.Helper()
	r, err := Local(o)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

func whoami(t *testing.T, dir string) string {
	t.Helper()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := &client.Client{BaseURL: cfg.URL, Token: cfg.Token, HTTP: &http.Client{Timeout: 3 * time.Second}}
	who, err := c.WhoAmI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return who
}

func TestFirstSetup(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api-service")
	r := w.local(Options{Dir: dir})
	if r.Name != "api-service" || !r.Local || !r.Created || r.Peer != "" || r.ProjectDir != dir {
		t.Fatalf("result = %+v", r)
	}
	fi, err := os.Stat(config.Path(dir))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config file: %v %v", fi, err)
	}
	if who := whoami(t, dir); who != "api-service" {
		t.Fatalf("whoami = %q", who)
	}
}

func TestSecondSetupPairs(t *testing.T) {
	w := newWorld(t)
	a, b := w.repo("api-service"), w.repo("web-app")
	w.local(Options{Dir: a})
	r := w.local(Options{Dir: b})
	if r.Peer != "api-service" || !r.Paired {
		t.Fatalf("result = %+v", r)
	}
	first, _ := config.Load(a)
	if first.Peer != "web-app" {
		t.Fatalf("first repo's peer = %q, want web-app", first.Peer)
	}
}

func TestRerunChangesNothing(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	before, _ := config.Load(dir)
	r := w.local(Options{Dir: dir})
	after, _ := config.Load(dir)
	if r.Created || before != after {
		t.Fatalf("created=%v before=%+v after=%+v", r.Created, before, after)
	}
}

func TestRerunRestartsServer(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	if err := localserver.Stop(w.home); err != nil {
		t.Fatal(err)
	}
	w.local(Options{Dir: dir})
	if who := whoami(t, dir); who != "api" {
		t.Fatalf("whoami = %q", who)
	}
}

func TestThirdRepoNeedsPeer(t *testing.T) {
	w := newWorld(t)
	w.local(Options{Dir: w.repo("api-service")})
	w.local(Options{Dir: w.repo("web-app")})
	c := w.repo("mobile")
	r := w.local(Options{Dir: c})
	if r.Peer != "" || !strings.Contains(strings.Join(r.Notes, "\n"), "addresses them by name") {
		t.Fatalf("result = %+v", r)
	}
	var out strings.Builder
	Print(&out, r)
	if !strings.Contains(out.String(), "peer:    none set (other agents: api-service, web-app)") || strings.Contains(out.String(), "Next:") {
		t.Fatalf("summary for a third repo:\n%s", out.String())
	}
	r = w.local(Options{Dir: c, Peer: "api-service"})
	if r.Peer != "api-service" {
		t.Fatalf("result = %+v", r)
	}
	if _, err := Local(Options{Dir: w.repo("other"), Peer: "nobody"}); err == nil {
		t.Fatal("unknown -peer accepted")
	}
}

func TestNameCollision(t *testing.T) {
	w := newWorld(t)
	w.local(Options{Dir: w.repo("one", "app")})
	second := w.repo("two", "app")
	if _, err := Local(Options{Dir: second}); err == nil || !strings.Contains(err.Error(), "-name") {
		t.Fatalf("err = %v, want a collision mentioning -name", err)
	}
	if _, err := os.Stat(config.Path(second)); !os.IsNotExist(err) {
		t.Fatal("config written despite the collision")
	}
	if r := w.local(Options{Dir: second, Name: "app2"}); r.Name != "app2" {
		t.Fatalf("result = %+v", r)
	}
}

func TestCleanName(t *testing.T) {
	if got, err := CleanName("My App_v2"); err != nil || got != "my-app-v2" {
		t.Fatalf("CleanName = %q, %v", got, err)
	}
	for _, bad := range []string{"___", "Human", "", "all", "All"} {
		if _, err := CleanName(bad); err == nil || !strings.Contains(err.Error(), "-name") {
			t.Fatalf("CleanName(%q) err = %v", bad, err)
		}
	}
}

func TestSetupFromSubdirectory(t *testing.T) {
	w := newWorld(t)
	root := w.repo("api")
	w.local(Options{Dir: root})
	sub := w.repo("api", "pkg", "x")
	r := w.local(Options{Dir: sub})
	if r.ProjectDir != root || r.Created {
		t.Fatalf("result = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(sub, ".handoff")); !os.IsNotExist(err) {
		t.Fatal("nested .handoff created")
	}
}

func TestStatusReportsEnvOverride(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	t.Setenv("HANDOFF_URL", "http://127.0.0.1:9")
	r, err := Status(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.Notes, "\n"), "HANDOFF_URL in the environment overrides") {
		t.Fatalf("notes = %q", r.Notes)
	}
	if r.URL != "http://127.0.0.1:9" {
		t.Fatalf("URL = %q, want the one in effect", r.URL)
	}
}

func TestStatusNotSetUp(t *testing.T) {
	w := newWorld(t)
	if _, err := Status(Options{Dir: w.repo("empty")}); err != config.ErrNotSetUp {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(w.home); !os.IsNotExist(err) {
		t.Fatal("Status created machine state")
	}
}

func TestPrintHidesToken(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	r := w.local(Options{Dir: dir})
	cfg, _ := config.Load(dir)
	var buf bytes.Buffer
	Print(&buf, r)
	out := buf.String()
	if strings.Contains(out, cfg.Token) {
		t.Fatal("summary contains the token")
	}
	for _, want := range []string{"agent:   api", "server:  http://127.0.0.1:", "peer:    none yet", "/handoff:setup"} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary missing %q:\n%s", want, out)
		}
	}
}

// -status must not send the token to another program that took the port.
func TestStatusSendsNoTokenToStranger(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	st, _ := localserver.LoadState(w.home)
	if err := localserver.Stop(w.home); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", st.Port))
	if err != nil {
		t.Fatal(err)
	}
	var sawAuth atomic.Bool
	stranger := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}
		rw.Write([]byte("ok"))
	})}
	go stranger.Serve(l)
	defer stranger.Close()

	r, err := Status(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if sawAuth.Load() {
		t.Fatal("status sent the token to a program that is not our server")
	}
	if !strings.Contains(strings.Join(r.Notes, "\n"), "not running") {
		t.Fatalf("notes = %q", r.Notes)
	}
}

// Setting a repo up again under a new name must not leave the old name
// behind as a phantom peer.
func TestRenameDoesNotPairWithOldName(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	if _, err := Local(Options{Dir: dir, Name: "backend"}); err == nil || !strings.Contains(err.Error(), "already set up") {
		t.Fatalf("rerun with a different -name: err = %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dir, ".handoff")); err != nil {
		t.Fatal(err)
	}
	r := w.local(Options{Dir: dir, Name: "backend"})
	if r.Name != "backend" || r.Peer != "" {
		t.Fatalf("result = %+v, want no peer", r)
	}
	agents, _ := localserver.Agents(w.home)
	if len(agents) != 1 || agents["backend"] != dir {
		t.Fatalf("agents = %v", agents)
	}
	other := w.local(Options{Dir: w.repo("web")})
	if other.Peer != "backend" || !other.Paired {
		t.Fatalf("second repo = %+v", other)
	}
}

func TestSetupNotesEnvOverride(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	t.Setenv("HANDOFF_URL", "http://127.0.0.1:9")
	r := w.local(Options{Dir: dir})
	if !strings.Contains(strings.Join(r.Notes, "\n"), "HANDOFF_URL in the environment overrides") {
		t.Fatalf("notes = %q", r.Notes)
	}
}
