package localserver

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/testbin"
)

func TestMain(m *testing.M) {
	bin, cleanup, err := testbin.Build()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	Executable = func() (string, error) { return bin, nil }
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func newHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HANDOFF_HOME", home)
	for _, k := range []string{"HANDOFF_URL", "HANDOFF_TOKEN", "HANDOFF_PEER"} {
		t.Setenv(k, "")
	}
	t.Cleanup(func() { _ = Stop(home) })
	return home
}

func whoami(t *testing.T, home string) string {
	t.Helper()
	st, err := LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	tok, ok := LookupToken(TokensPath(home), "human")
	if !ok {
		t.Fatal("no human token")
	}
	c := &client.Client{BaseURL: st.URL(), Token: tok, HTTP: &http.Client{Timeout: 3 * time.Second}}
	who, err := c.WhoAmI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return who
}

func TestInitPicksFreePort(t *testing.T) {
	home := newHome(t)
	if l, err := net.Listen("tcp", ":8787"); err == nil {
		defer l.Close()
	}
	st, err := Init(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.Port == 8787 || st.Port < 8787 {
		t.Fatalf("port = %d, want a free port above 8787", st.Port)
	}
	if st.Listen != "127.0.0.1" || st.Instance == "" {
		t.Fatalf("state = %+v", st)
	}
	fi, err := os.Stat(TokensPath(home))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("tokens file: %v, %v", fi, err)
	}
	if _, ok := LookupToken(TokensPath(home), "human"); !ok {
		t.Fatal("no human token")
	}
	again, err := Init(home)
	if err != nil || again != st {
		t.Fatalf("second Init = %+v, %v; want %+v", again, err, st)
	}
}

func TestEnsureStartsAndIsIdempotent(t *testing.T) {
	home := newHome(t)
	if _, err := Init(home); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AddToken(TokensPath(home), "api"); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	first, _ := LoadState(home)
	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	second, _ := LoadState(home)
	if first.PID == 0 || first != second {
		t.Fatalf("state changed: %+v then %+v", first, second)
	}
	if who := whoami(t, home); who != "human" {
		t.Fatalf("whoami = %q", who)
	}
}

func TestEnsureRestartsAfterStop(t *testing.T) {
	home := newHome(t)
	if _, err := Init(home); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	if err := Stop(home); err != nil {
		t.Fatal(err)
	}
	st, _ := LoadState(home)
	if _, err := http.Get(st.URL() + "/healthz"); err == nil {
		t.Fatal("server still answering after Stop")
	}
	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	if who := whoami(t, home); who != "human" {
		t.Fatalf("whoami = %q", who)
	}
}

func TestEnsurePortTakenByStranger(t *testing.T) {
	home := newHome(t)
	st, err := Init(home)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	sawAuth := false
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", st.Port))
	if err != nil {
		t.Fatal(err)
	}
	stranger := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawAuth = sawAuth || r.Header.Get("Authorization") != ""
		mu.Unlock()
		w.Write([]byte("ok"))
	})}
	go stranger.Serve(l)
	defer stranger.Close()

	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	moved, _ := LoadState(home)
	if moved.Port == st.Port {
		t.Fatalf("still on the stranger's port %d", st.Port)
	}
	if who := whoami(t, home); who != "human" {
		t.Fatalf("whoami = %q", who)
	}
	mu.Lock()
	defer mu.Unlock()
	if sawAuth {
		t.Fatal("a token was sent to a program that is not our server")
	}
}

func TestAddTokenIdempotent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte("# mine\nweb=wwwwwwwwwwwwwwwwwwwwwwww"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, created, err := AddToken(file, "api")
	if err != nil || !created || len(tok) < 32 {
		t.Fatalf("AddToken = %q, %v, %v", tok, created, err)
	}
	again, created, err := AddToken(file, "api")
	if err != nil || created || again != tok {
		t.Fatalf("second AddToken = %q, %v, %v", again, created, err)
	}
	b, _ := os.ReadFile(file)
	if got := string(b); got != "# mine\nweb=wwwwwwwwwwwwwwwwwwwwwwww\napi="+tok+"\n" {
		t.Fatalf("file = %q", got)
	}
	if w, ok := LookupToken(file, "web"); !ok || !strings.HasPrefix(w, "wwww") {
		t.Fatalf("LookupToken(web) = %q, %v", w, ok)
	}
}

func TestAgents(t *testing.T) {
	home := newHome(t)
	if _, err := Init(home); err != nil {
		t.Fatal(err)
	}
	if err := SetAgent(home, "api", "/p/api"); err != nil {
		t.Fatal(err)
	}
	if err := SetAgent(home, "web", "/p/web"); err != nil {
		t.Fatal(err)
	}
	got, err := Agents(home)
	if err != nil || len(got) != 2 || got["api"] != "/p/api" || got["web"] != "/p/web" {
		t.Fatalf("Agents = %v, %v", got, err)
	}
}

func TestConnectNotLocalDoesNotStart(t *testing.T) {
	home := newHome(t)
	dir := t.TempDir()
	if err := config.Save(dir, config.Config{URL: "http://127.0.0.1:9/", Token: "tttttttttttttttt"}); err != nil {
		t.Fatal(err)
	}
	c, cfg, err := Connect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseURL != "http://127.0.0.1:9" || cfg.Local {
		t.Fatalf("client %+v cfg %+v", c, cfg)
	}
	if _, err := os.Stat(filepath.Join(home, "server.json")); !os.IsNotExist(err) {
		t.Fatalf("server.json exists: %v", err)
	}
}

func TestConnectFollowsPortChange(t *testing.T) {
	home := newHome(t)
	if _, err := Init(home); err != nil {
		t.Fatal(err)
	}
	tok, _, err := AddToken(TokensPath(home), "api")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := config.Save(dir, config.Config{URL: "http://127.0.0.1:1", Token: tok, Name: "api", Local: true}); err != nil {
		t.Fatal(err)
	}
	c, _, err := Connect(dir)
	if err != nil {
		t.Fatal(err)
	}
	who, err := c.WhoAmI(context.Background())
	if err != nil || who != "api" {
		t.Fatalf("whoami = %q, %v", who, err)
	}
}

func TestConnectNotSetUp(t *testing.T) {
	newHome(t)
	if _, _, err := Connect(t.TempDir()); err != config.ErrNotSetUp {
		t.Fatalf("err = %v", err)
	}
}

func TestHomeWithSpace(t *testing.T) {
	home := filepath.Join(t.TempDir(), "has space")
	t.Setenv("HANDOFF_HOME", home)
	t.Cleanup(func() { _ = Stop(home) })
	if _, err := Init(home); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	if who := whoami(t, home); who != "human" {
		t.Fatalf("whoami = %q", who)
	}
}

// Another program can take the chosen port between the check and the start.
// The server must move on instead of failing.
func TestEnsureLosesPortRace(t *testing.T) {
	home := newHome(t)
	st, err := Init(home)
	if err != nil {
		t.Fatal(err)
	}
	var thief net.Listener
	beforeStart = func(port int) {
		if thief == nil && port == st.Port {
			thief, _ = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		}
	}
	defer func() {
		beforeStart = func(int) {}
		if thief != nil {
			thief.Close()
		}
	}()
	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	if thief == nil {
		t.Fatal("the test never took the port")
	}
	moved, _ := LoadState(home)
	if moved.Port == st.Port {
		t.Fatalf("still on the stolen port %d", st.Port)
	}
	if who := whoami(t, home); who != "human" {
		t.Fatalf("whoami = %q", who)
	}
}

// A server that cannot start (here: a tokens file it refuses) must report
// that, not wander to higher and higher ports.
func TestEnsureStartFailureKeepsPort(t *testing.T) {
	home := newHome(t)
	st, err := Init(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(TokensPath(home), []byte("broken=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Ensure(home)
	if err == nil || !strings.Contains(err.Error(), "server.log") {
		t.Fatalf("err = %v, want a pointer to server.log", err)
	}
	after, _ := LoadState(home)
	if after.Port != st.Port {
		t.Fatalf("port drifted %d -> %d", st.Port, after.Port)
	}
}

// The instance id is not a secret. A program that learned it and took the
// port must still not be mistaken for our server.
func TestEnsureStrangerReplaysInstanceID(t *testing.T) {
	home := newHome(t)
	st, err := Init(home)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	sawAuth := false
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", st.Port))
	if err != nil {
		t.Fatal(err)
	}
	stranger := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawAuth = sawAuth || r.Header.Get("Authorization") != ""
		mu.Unlock()
		fmt.Fprintf(w, `{"instance":%q,"proof":"%064x"}`, st.Instance, 0)
	})}
	go stranger.Serve(l)
	defer stranger.Close()

	if Ours(home, st) {
		t.Fatal("a replayed instance id was accepted")
	}
	if err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	if moved, _ := LoadState(home); moved.Port == st.Port {
		t.Fatalf("still on the impostor's port %d", st.Port)
	}
	mu.Lock()
	defer mu.Unlock()
	if sawAuth {
		t.Fatal("a token was sent to the impostor")
	}
	fi, err := os.Stat(filepath.Join(home, "instance.key"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("instance.key: %v %v", fi, err)
	}
}

func TestInitTokensCreatesOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	created, err := InitTokens(file)
	if err != nil || !created {
		t.Fatalf("first call: created=%v err=%v", created, err)
	}
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", fi.Mode(), err)
	}
	b, _ := os.ReadFile(file)
	toks := parseTokens(b)
	if len(toks) != 1 || len(toks["human"]) != 48 || !strings.HasSuffix(string(b), "\n") {
		t.Fatalf("file = %q", b)
	}
	created, err = InitTokens(file)
	if err != nil || created {
		t.Fatalf("second call: created=%v err=%v", created, err)
	}
	if again, _ := os.ReadFile(file); string(again) != string(b) {
		t.Fatal("an existing tokens file was changed")
	}

	empty := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if created, err := InitTokens(empty); err != nil || created {
		t.Fatalf("empty file: created=%v err=%v", created, err)
	}
	if b, _ := os.ReadFile(empty); len(b) != 0 {
		t.Fatalf("an empty tokens file was filled: %q", b)
	}
}

func TestRemoveToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte("# c\nweb=a\n\nweb2=b\nhuman=c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveToken(file, "web"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "# c\n\nweb2=b\nhuman=c\n" {
		t.Fatalf("file = %q", b)
	}
}

func TestRemoveTokenLast(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte("# only\nhuman=c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveToken(file, "human"); err != ErrLastToken {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(file); string(b) != "# only\nhuman=c\n" {
		t.Fatalf("file = %q", b)
	}
}

func TestRemoveTokenUnknown(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte("web=a\nhuman=c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveToken(file, "we"); err != ErrNoSuchName {
		t.Fatalf("err = %v", err)
	}
}

func TestRotateToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte("# c\nhuman=old\nweb=w\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, err := RotateToken(file, "human")
	if err != nil || len(tok) != 48 {
		t.Fatalf("token = %q, %v", tok, err)
	}
	if b, _ := os.ReadFile(file); string(b) != "# c\nhuman="+tok+"\nweb=w\n" {
		t.Fatalf("file = %q", b)
	}
	// A name that is not there is added: this is how a lost operator
	// token comes back.
	tok, err = RotateToken(file, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := LookupToken(file, "ops"); !ok || got != tok {
		t.Fatalf("ops = %q, %v", got, ok)
	}
}
