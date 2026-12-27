package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/server"
	"github.com/dsandor/handoff/internal/store"
)

const (
	tokA = "aaaaaaaaaaaaaaaaaaaaaaaa"
	tokB = "bbbbbbbbbbbbbbbbbbbbbbbb"
	tokH = "hhhhhhhhhhhhhhhhhhhhhhhh"
)

func setup(t *testing.T, maxHops int) (*client.Client, *client.Client, string) {
	t.Helper()
	data := filepath.Join(t.TempDir(), "h.json")
	st, err := store.Open(data, maxHops)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.New(st, map[string]string{"api": tokA, "web": tokB, "human": tokH}, server.Options{}))
	t.Cleanup(ts.Close)
	mk := func(tok string) *client.Client { return &client.Client{BaseURL: ts.URL, Token: tok, HTTP: ts.Client()} }
	return mk(tokA), mk(tokB), data
}

func TestPingPong(t *testing.T) {
	api, web, data := setup(t, 30)
	ctx := context.Background()

	// web long-polls; api sends; web wakes up.
	got := make(chan []store.Handoff, 1)
	go func() {
		l, err := web.Inbox(ctx, "pending", 5*time.Second)
		if err != nil {
			t.Error(err)
		}
		got <- l
	}()
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	h1, err := api.Send(ctx, store.Handoff{To: "web", Title: "add field", Body: "contract v2 adds `nickname`", From: "spoofed"})
	if err != nil {
		t.Fatal(err)
	}
	if h1.From != "api" {
		t.Fatalf("from should come from token, got %q", h1.From)
	}
	l := <-got
	if len(l) != 1 || l[0].ID != h1.ID || time.Since(start) > time.Second {
		t.Fatalf("long poll did not wake promptly: %+v", l)
	}

	if _, err := web.Claim(ctx, h1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Claim(ctx, h1.ID); err == nil {
		t.Fatal("sender must not claim")
	}
	h2, err := web.Send(ctx, store.Handoff{To: "api", ReplyTo: h1.ID, Kind: "response", Title: "done", Body: "UI shows nickname"})
	if err != nil {
		t.Fatal(err)
	}
	if h2.Thread != h1.Thread || h2.Hop != 1 {
		t.Fatalf("thread/hop wrong: %+v", h2)
	}
	if p, _ := web.Get(ctx, h1.ID); p.Status != store.StatusCompleted {
		t.Fatalf("reply should complete parent, got %s", p.Status)
	}
	th, err := api.Thread(ctx, h1.Thread)
	if err != nil || len(th) != 2 {
		t.Fatalf("thread: %v %d", err, len(th))
	}

	// persistence survives reopen
	st2, err := store.Open(data, 30)
	if err != nil {
		t.Fatal(err)
	}
	if l := st2.List("api", "pending"); len(l) != 1 || l[0].ID != h2.ID {
		t.Fatalf("persistence: %+v", l)
	}
}

func TestHopLimitAndAuth(t *testing.T) {
	api, web, _ := setup(t, 2)
	ctx := context.Background()
	h, _ := api.Send(ctx, store.Handoff{To: "web", Title: "t", Body: "b"})
	h, err := web.Send(ctx, store.Handoff{To: "api", ReplyTo: h.ID, Kind: "response", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Send(ctx, store.Handoff{To: "web", ReplyTo: h.ID, Kind: "request", Title: "t", Body: "b"}); err == nil || !strings.Contains(err.Error(), "hop limit") {
		t.Fatalf("expected hop limit, got %v", err)
	}
	if _, err := api.Send(ctx, store.Handoff{To: "web", ReplyTo: h.ID, Kind: "needs_human", Title: "stuck", Body: "b"}); err != nil {
		t.Fatalf("needs_human must be allowed past the limit: %v", err)
	}

	bad := &client.Client{BaseURL: api.BaseURL, Token: "nope-nope-nope-nope", HTTP: api.HTTP}
	if _, err := bad.Inbox(ctx, "", 0); err == nil {
		t.Fatal("bad token accepted")
	}
	if _, err := api.Send(ctx, store.Handoff{To: "ghost", Title: "t", Body: "b"}); err == nil {
		t.Fatal("unknown recipient accepted")
	}
}

func TestGuardsAndHuman(t *testing.T) {
	api, web, _ := setup(t, 30)
	human := &client.Client{BaseURL: api.BaseURL, Token: tokH, HTTP: api.HTTP}
	ctx := context.Background()

	// secret-looking text is refused and not stored
	fakeKey := "AKIA" + "ABCDEFGHIJKLMNOP"
	if _, err := api.Send(ctx, store.Handoff{To: "web", Title: "creds", Body: "use " + fakeKey}); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected secret refusal, got %v", err)
	}
	if l, _ := web.Inbox(ctx, "all", 0); len(l) != 0 {
		t.Fatal("refused handoff was stored")
	}

	// a new thread must start with a request
	if _, err := api.Send(ctx, store.Handoff{To: "web", Kind: "response", Title: "t", Body: "b"}); err == nil {
		t.Fatal("thread started with response")
	}

	h1, _ := api.Send(ctx, store.Handoff{To: "web", Title: "rename field", Body: "nickname -> displayName"})

	// presence: web long-polling shows as waiting
	go web.Inbox(ctx, "pending", 2*time.Second)
	web.Claim(ctx, h1.ID)
	agents, err := api.Agents(ctx)
	if err != nil || len(agents) != 3 {
		t.Fatalf("agents: %v %v", agents, err)
	}

	// only the opener may close
	if _, err := web.Send(ctx, store.Handoff{To: "api", ReplyTo: h1.ID, Kind: "done", Title: "t", Body: "b"}); err == nil || !strings.Contains(err.Error(), "only api") {
		t.Fatalf("responder closed the thread: %v", err)
	}
	h2, err := web.Send(ctx, store.Handoff{To: "api", ReplyTo: h1.ID, Kind: "response", Title: "renamed", Body: "done, tests pass"})
	if err != nil {
		t.Fatal(err)
	}

	// human sees everything, posts a note that doesn't burn a hop
	note, err := human.Send(ctx, store.Handoff{To: "api", ReplyTo: h2.ID, Kind: "note", Title: "also", Body: "keep the old name as an alias"})
	if err != nil || !note.Human || note.Hop != h2.Hop {
		t.Fatalf("note: %+v %v", note, err)
	}
	if _, err := api.Send(ctx, store.Handoff{To: "web", ReplyTo: h2.ID, Kind: "note", Title: "t", Body: "b"}); err == nil {
		t.Fatal("agent sent a note")
	}
	if th, err := human.Threads(ctx); err != nil || len(th) != 1 || th[0].Status != store.ThreadOpen || th[0].BallWith != "api" {
		t.Fatalf("threads: %+v %v", th, err)
	}
	if hits, _ := web.Search(ctx, "DISPLAYNAME"); len(hits) != 1 {
		t.Fatalf("search hits: %d", len(hits))
	}

	// opener closes; closed thread refuses more work
	if _, err := api.Send(ctx, store.Handoff{To: "web", ReplyTo: note.ID, Kind: "done", Title: "shipped", Body: "verified"}); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Send(ctx, store.Handoff{To: "api", ReplyTo: h1.ID, Kind: "request", Title: "more", Body: "b"}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("closed thread accepted work: %v", err)
	}
	if th, _ := api.Threads(ctx); th[0].Status != store.ThreadDone {
		t.Fatalf("status %s", th[0].Status)
	}
}

func rawGet(t *testing.T, url, tok string) int {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func reloadServer(t *testing.T, content string) (url, tokensFile string) {
	t.Helper()
	tokensFile = filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(tokensFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	agents, err := server.ParseTokens(strings.Split(content, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open("", 30)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.New(st, agents, server.Options{TokensFile: tokensFile, Instance: "inst-1"}))
	t.Cleanup(ts.Close)
	return ts.URL, tokensFile
}

func touchLater(t *testing.T, path string) {
	t.Helper()
	later := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

func TestTokenReload(t *testing.T) {
	url, file := reloadServer(t, "api="+tokA+"\n")
	if got := rawGet(t, url+"/v1/whoami", tokB); got != 401 {
		t.Fatalf("unknown token: %d, want 401", got)
	}
	if err := os.WriteFile(file, []byte("api="+tokA+"\nweb="+tokB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	touchLater(t, file)
	time.Sleep(1100 * time.Millisecond) // reloads are limited to one per second
	if got := rawGet(t, url+"/v1/whoami", tokB); got != 200 {
		t.Fatalf("after reload: %d, want 200", got)
	}
	c := &client.Client{BaseURL: url, Token: tokA, HTTP: http.DefaultClient}
	list, err := c.Agents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range list {
		found = found || a.Name == "web"
	}
	if !found {
		t.Fatalf("web missing from agents: %+v", list)
	}
}

func TestTokenReloadIgnoresBadFile(t *testing.T) {
	url, file := reloadServer(t, "api="+tokA+"\n")
	if err := os.WriteFile(file, []byte("web=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	touchLater(t, file)
	time.Sleep(1100 * time.Millisecond)
	if got := rawGet(t, url+"/v1/whoami", tokB); got != 401 {
		t.Fatalf("unknown token: %d, want 401", got)
	}
	if got := rawGet(t, url+"/v1/whoami", tokA); got != 200 {
		t.Fatalf("api after bad reload: %d, want 200", got)
	}
}

func TestParseTokens(t *testing.T) {
	got, err := server.ParseTokens([]string{"# comment", "", " api = " + tokA + " ", "web=" + tokB})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["api"] != tokA || got["web"] != tokB {
		t.Fatalf("got %v", got)
	}
	if _, err := server.ParseTokens([]string{"x=short"}); err == nil {
		t.Fatal("short token accepted")
	}
}

func TestInstanceNeedsNoToken(t *testing.T) {
	url, _ := reloadServer(t, "api="+tokA+"\n")
	resp, err := http.Get(url + "/v1/instance")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Instance string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Instance != "inst-1" {
		t.Fatalf("instance = %q, %v (status %d)", out.Instance, err, resp.StatusCode)
	}
	api, _, _ := setup(t, 30)
	if got := rawGet(t, api.BaseURL+"/v1/instance", ""); got != 404 {
		t.Fatalf("no instance configured: %d, want 404", got)
	}
}

// Removing a line from the tokens file must revoke that token, without
// anyone having to present an unknown token first.
func TestTokenRemovalRevokes(t *testing.T) {
	url, file := reloadServer(t, "api="+tokA+"\nweb="+tokB+"\n")
	if got := rawGet(t, url+"/v1/whoami", tokB); got != 200 {
		t.Fatalf("before removal: %d", got)
	}
	if err := os.WriteFile(file, []byte("api="+tokA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	touchLater(t, file)
	time.Sleep(1100 * time.Millisecond)
	if got := rawGet(t, url+"/v1/whoami", tokB); got != 401 {
		t.Fatalf("removed token: %d, want 401", got)
	}
	c := &client.Client{BaseURL: url, Token: tokA, HTTP: http.DefaultClient}
	list, err := c.Agents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Name == "web" {
			t.Fatal("removed agent still listed")
		}
	}
	if _, err := c.Send(context.Background(), store.Handoff{To: "web", Kind: "request", Title: "t", Body: "b"}); err == nil {
		t.Fatal("send to a removed agent accepted")
	}
}

// With a key, the server proves it holds the key for a nonce the client
// picks, so the id alone cannot be replayed by another program.
func TestInstanceProof(t *testing.T) {
	st, _ := store.Open("", 30)
	key := []byte("0123456789abcdef0123456789abcdef")
	ts := httptest.NewServer(server.New(st, map[string]string{"api": tokA}, server.Options{Instance: "inst-1", InstanceKey: key}))
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/v1/instance?nonce=abc123")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Instance, Proof string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Instance != "inst-1" || out.Proof != server.InstanceProof(key, "abc123") || out.Proof == "" {
		t.Fatalf("got %+v", out)
	}
	if out.Proof == server.InstanceProof(key, "other") || out.Proof == server.InstanceProof([]byte("wrong key"), "abc123") {
		t.Fatal("proof does not depend on the nonce and the key")
	}
	if strings.Contains(out.Proof, string(key)) {
		t.Fatal("the key leaked")
	}
}

// A line with the wrong separator is all token as far as the parser can
// tell, so the error must not repeat it: errors end up in the server log.
func TestParseTokensErrorHidesTheLine(t *testing.T) {
	_, err := server.ParseTokens([]string{"api=" + tokA, "web:" + tokB})
	if err == nil {
		t.Fatal("a line without = was accepted")
	}
	if strings.Contains(err.Error(), tokB) {
		t.Fatalf("the error repeats the token: %v", err)
	}
	if !strings.Contains(err.Error(), "entry 2") {
		t.Fatalf("the error does not say which entry: %v", err)
	}
}

func TestHealthzIsNotLogged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	st, _ := store.Open("", 60)
	ts := httptest.NewServer(server.New(st, map[string]string{"api": tokA}, server.Options{}))
	defer ts.Close()
	for _, path := range []string{"/healthz", "/v1/instance"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if strings.Contains(buf.String(), "/healthz") {
		t.Fatalf("health checks are logged:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "/v1/instance") {
		t.Fatalf("other requests are no longer logged:\n%s", buf.String())
	}
}
