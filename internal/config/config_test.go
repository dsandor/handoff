package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HANDOFF_URL", "HANDOFF_TOKEN", "HANDOFF_PEER", "HANDOFF_HOME"} {
		t.Setenv(k, "")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := Config{URL: "http://127.0.0.1:8791", Token: "tttttttttttttttttttttttt", Name: "api", Peer: "web", Local: true}
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
	}
	gi, err := os.ReadFile(filepath.Join(dir, ".handoff", ".gitignore"))
	if err != nil || string(gi) != "*\n" {
		t.Fatalf(".gitignore = %q, %v", gi, err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if _, err := Load(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load of empty dir: %v, want ErrNotExist", err)
	}
}

func TestFindWalksUp(t *testing.T) {
	root := t.TempDir()
	if err := Save(root, Config{URL: "http://x", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, ok := Find(sub)
	if !ok || got != root {
		t.Fatalf("Find = %q, %v; want %q, true", got, ok, root)
	}
	if got, ok := Find(t.TempDir()); ok || got != "" {
		t.Fatalf("Find of unrelated dir = %q, %v", got, ok)
	}
}

func TestResolveEnvWins(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	if err := Save(dir, Config{URL: "http://127.0.0.1:1", Token: "filetoken", Peer: "web", Local: true}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HANDOFF_URL", "http://other:2")
	c, pd, over, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.URL != "http://other:2" || c.Local || c.Token != "filetoken" || c.Peer != "web" || pd != dir {
		t.Fatalf("got %+v dir %q", c, pd)
	}
	if !reflect.DeepEqual(over, []string{"HANDOFF_URL"}) {
		t.Fatalf("overridden = %v", over)
	}
}

func TestResolveEnvOnly(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("HANDOFF_URL", "http://h:1/")
	t.Setenv("HANDOFF_TOKEN", "envtoken")
	c, pd, over, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.URL != "http://h:1/" || c.Token != "envtoken" || pd != dir || len(over) != 0 {
		t.Fatalf("got %+v dir %q over %v", c, pd, over)
	}
}

func TestResolveNotSetUp(t *testing.T) {
	clearEnv(t)
	if _, _, _, err := Resolve(t.TempDir()); !errors.Is(err, ErrNotSetUp) {
		t.Fatalf("err = %v, want ErrNotSetUp", err)
	}
}

func TestHome(t *testing.T) {
	clearEnv(t)
	t.Setenv("HANDOFF_HOME", "/x")
	if h, err := Home(); err != nil || h != "/x" {
		t.Fatalf("Home = %q, %v", h, err)
	}
	t.Setenv("HANDOFF_HOME", "")
	h, err := Home()
	if err != nil || filepath.Base(h) != "handoff" {
		t.Fatalf("Home default = %q, %v", h, err)
	}
}

// An MCP config can pass a variable through unexpanded when it is unset;
// that text must not be mistaken for a setting.
func TestResolveIgnoresUnexpandedPlaceholders(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	if err := Save(dir, Config{URL: "http://127.0.0.1:1", Token: "filetoken", Peer: "web", Local: true}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HANDOFF_URL", "${HANDOFF_URL}")
	t.Setenv("HANDOFF_TOKEN", "${HANDOFF_TOKEN:-}")
	t.Setenv("HANDOFF_PEER", "${HANDOFF_PEER:-}")
	c, _, over, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.URL != "http://127.0.0.1:1" || c.Token != "filetoken" || c.Peer != "web" || !c.Local || len(over) != 0 {
		t.Fatalf("got %+v over %v", c, over)
	}
}
