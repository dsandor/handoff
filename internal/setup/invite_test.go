package setup

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/localserver"
	"github.com/dsandor/handoff/internal/store"
)

func TestEncodeDecodeRoundTrip(t *testing.T) {
	want := Invite{URL: "http://10.0.0.5:8791", Token: "tttttttttttttttttttttttt", Name: "web", Peer: "api"}
	s := Encode(want)
	if !strings.HasPrefix(s, "handoff1.") || strings.ContainsAny(s, " \n=") {
		t.Fatalf("invite = %q", s)
	}
	got, err := Decode(s)
	if err != nil || got != want {
		t.Fatalf("Decode = %+v, %v", got, err)
	}
}

func TestDecodeTolerant(t *testing.T) {
	want := Invite{URL: "https://h.example", Token: "tttttttttttttttttttttttt", Name: "web", Peer: "api"}
	inv := Encode(want)
	for _, in := range []string{"  \"" + inv + "\"\n", "`" + inv + "`", "/handoff:setup " + inv, "'" + inv + "'"} {
		got, err := Decode(in)
		if err != nil || got != want {
			t.Fatalf("Decode(%q) = %+v, %v", in, got, err)
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	enc := func(js string) string { return "handoff1." + base64.RawURLEncoding.EncodeToString([]byte(js)) }
	for _, in := range []string{
		"nope",
		"handoff1.!!!",
		enc(`{}`),
		enc(`not json`),
		enc(`{"url":"ftp://h","token":"tttttttttttttttt","name":"web"}`),
		enc(`{"url":"http://h","token":"","name":"web"}`),
	} {
		if _, err := Decode(in); err == nil {
			t.Fatalf("Decode(%q) accepted", in)
		}
	}
}

func TestInviteRefusesLoopback(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	before, _ := localserver.LoadState(w.home)
	_, err := CreateInvite(InviteOptions{Dir: dir, Name: "web", Out: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "only listens on this machine") || !strings.Contains(err.Error(), "-url") {
		t.Fatalf("err = %v", err)
	}
	after, _ := localserver.LoadState(w.home)
	if before != after {
		t.Fatalf("state changed: %+v -> %+v", before, after)
	}
	if _, ok := localserver.LookupToken(localserver.TokensPath(w.home), "web"); ok {
		t.Fatal("a token was created for a refused invite")
	}
}

func TestInviteNeedsSetup(t *testing.T) {
	w := newWorld(t)
	if _, err := CreateInvite(InviteOptions{Dir: w.repo("empty"), Name: "web", URL: "http://h:1", Out: &bytes.Buffer{}}); err == nil || !strings.Contains(err.Error(), "/handoff:setup") {
		t.Fatalf("err = %v", err)
	}
}

func TestInviteOpensServerAndJoinWorks(t *testing.T) {
	w := newWorld(t)
	inviter := w.repo("api")
	w.local(Options{Dir: inviter})
	st, _ := localserver.LoadState(w.home)
	var out bytes.Buffer
	res, err := CreateInvite(InviteOptions{Dir: inviter, Name: "web", URL: st.URL(), Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	inv := res.Line
	opened, _ := localserver.LoadState(w.home)
	if opened.Listen != "" || opened.PublicURL != st.URL() {
		t.Fatalf("state = %+v", opened)
	}
	if !strings.Contains(out.String(), "Warning: the server now accepts connections from other machines over plain HTTP.") {
		t.Fatalf("output = %q", out.String())
	}

	joiner := w.repo("elsewhere", "frontend")
	r, err := Join(Options{Dir: joiner}, "/handoff:setup "+inv)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load(joiner)
	if cfg.Local || cfg.Name != "web" || cfg.Peer != "api" || !r.Created || r.Local {
		t.Fatalf("joiner config = %+v result = %+v", cfg, r)
	}
	mine, _ := config.Load(inviter)
	if mine.Peer != "web" {
		t.Fatalf("inviter's peer = %q, want web", mine.Peer)
	}

	ctx := context.Background()
	from, _, err := localserver.Connect(inviter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := from.Send(ctx, store.Handoff{To: "web", Kind: "request", Title: "Across the invite", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	to := &client.Client{BaseURL: cfg.URL, Token: cfg.Token, HTTP: &http.Client{}}
	list, err := to.Inbox(ctx, "pending", 0)
	if err != nil || len(list) != 1 || list[0].Title != "Across the invite" {
		t.Fatalf("joiner inbox = %+v, %v", list, err)
	}

	// A second invite needs no -url: the server is already reachable.
	if _, err := CreateInvite(InviteOptions{Dir: inviter, Name: "mobile", Out: &bytes.Buffer{}}); err != nil {
		t.Fatal(err)
	}
}

func TestInviteRefusesLocalName(t *testing.T) {
	w := newWorld(t)
	a := w.repo("api")
	w.local(Options{Dir: a})
	w.local(Options{Dir: w.repo("web")})
	st, _ := localserver.LoadState(w.home)
	if _, err := CreateInvite(InviteOptions{Dir: a, Name: "web", URL: st.URL(), Out: &bytes.Buffer{}}); err == nil {
		t.Fatal("invited a name that belongs to a local project")
	}
}

func TestJoinBadTokenWritesNothing(t *testing.T) {
	w := newWorld(t)
	w.local(Options{Dir: w.repo("api")})
	st, _ := localserver.LoadState(w.home)
	joiner := w.repo("frontend")
	bad := Encode(Invite{URL: st.URL(), Token: "ffffffffffffffffffffffff", Name: "web", Peer: "api"})
	if _, err := Join(Options{Dir: joiner}, bad); err == nil {
		t.Fatal("joined with a bad token")
	}
	if _, err := os.Stat(filepath.Join(joiner, ".handoff")); !os.IsNotExist(err) {
		t.Fatal(".handoff written for a failed join")
	}
}

func TestJoinDoesNotOverwrite(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	st, _ := localserver.LoadState(w.home)
	inv := Encode(Invite{URL: st.URL(), Token: "ffffffffffffffffffffffff", Name: "web", Peer: "x"})
	if _, err := Join(Options{Dir: dir}, inv); err == nil || !strings.Contains(err.Error(), "already set up") {
		t.Fatalf("err = %v", err)
	}
}

func TestInviteWithTokensFile(t *testing.T) {
	w := newWorld(t)
	file := filepath.Join(w.repo("srv"), "tokens.txt")
	if err := os.WriteFile(file, []byte("api=aaaaaaaaaaaaaaaaaaaaaaaa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateInvite(InviteOptions{Dir: w.repo("srv"), Name: "web", TokensFile: file, Out: &bytes.Buffer{}}); err == nil || !strings.Contains(err.Error(), "-url") {
		t.Fatalf("no -url: err = %v", err)
	}
	res, err := CreateInvite(InviteOptions{Dir: w.repo("srv"), Name: "web", TokensFile: file, URL: "https://handoff.example", Out: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Decode(res.Line)
	if err != nil || inv.Name != "web" || inv.URL != "https://handoff.example" {
		t.Fatalf("invite = %+v, %v", inv, err)
	}
	if tok, ok := localserver.LookupToken(file, "web"); !ok || tok != inv.Token {
		t.Fatal("tokens file does not hold the invited token")
	}
	if _, err := os.Stat(filepath.Join(w.home, "server.json")); !os.IsNotExist(err) {
		t.Fatal("a local server state was created")
	}
}

// readOnlyTokens writes a tokens file the test process cannot write to, the
// way a mounted Secret looks to the server.
func readOnlyTokens(t *testing.T, content string) string {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root can write any file")
	}
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte(content), 0o400); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestInviteOfflineNewName(t *testing.T) {
	file := readOnlyTokens(t, "human=xxxxxxxxxxxxxxxxxxxxxxxx\n")
	// No project here and no settings: the way it runs in a container.
	res, err := CreateInvite(InviteOptions{Dir: t.TempDir(), Name: "web", URL: "https://handoff.example/", TokensFile: file, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Decode(res.Line)
	if err != nil || inv.Name != "web" || inv.URL != "https://handoff.example" || inv.Peer != "" {
		t.Fatalf("invite = %+v, %v", inv, err)
	}
	if res.Existing || res.SecretLine != "web="+inv.Token || len(inv.Token) != 48 {
		t.Fatalf("result = %+v", res)
	}
	if b, _ := os.ReadFile(file); string(b) != "human=xxxxxxxxxxxxxxxxxxxxxxxx\n" {
		t.Fatalf("offline wrote the file: %q", b)
	}
}

func TestInviteOfflineExistingName(t *testing.T) {
	file := readOnlyTokens(t, "human=x\nweb=wwwwwwwwwwwwwwwwwwwwwwww\n")
	res, err := CreateInvite(InviteOptions{Dir: t.TempDir(), Name: "web", URL: "https://handoff.example", TokensFile: file, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := Decode(res.Line)
	if !res.Existing || res.SecretLine != "" || inv.Token != "wwwwwwwwwwwwwwwwwwwwwwww" {
		t.Fatalf("result = %+v, invite = %+v", res, inv)
	}
}

func TestInviteOfflineNoFile(t *testing.T) {
	res, err := CreateInvite(InviteOptions{Dir: t.TempDir(), Name: "web", URL: "https://handoff.example", Offline: true})
	if err != nil || res.SecretLine == "" || res.Existing {
		t.Fatalf("result = %+v, %v", res, err)
	}
	// A tokens file that is named but missing is the same: nothing to look in.
	res, err = CreateInvite(InviteOptions{Dir: t.TempDir(), Name: "web", URL: "https://handoff.example", TokensFile: filepath.Join(t.TempDir(), "none.txt"), Offline: true})
	if err != nil || res.SecretLine == "" {
		t.Fatalf("missing file: result = %+v, %v", res, err)
	}
}

func TestInviteOfflineNeedsURL(t *testing.T) {
	if _, err := CreateInvite(InviteOptions{Dir: t.TempDir(), Name: "web", Offline: true}); err == nil || !strings.Contains(err.Error(), "-url") {
		t.Fatalf("err = %v", err)
	}
}

func TestInviteReadOnlyNamesOffline(t *testing.T) {
	file := readOnlyTokens(t, "human=x\n")
	_, err := CreateInvite(InviteOptions{Dir: t.TempDir(), Name: "web", URL: "https://handoff.example", TokensFile: file})
	if err == nil || !strings.Contains(err.Error(), "read-only") || !strings.Contains(err.Error(), "-offline") {
		t.Fatalf("err = %v", err)
	}
}

func TestRevoke(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte("ops=o\nweb=w\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Revoke(file, "web"); err != nil {
		t.Fatal(err)
	}
	if _, ok := localserver.LookupToken(file, "web"); ok {
		t.Fatal("web is still in the file")
	}
	if err := Revoke(file, "web"); err == nil || !strings.Contains(err.Error(), "no such name") {
		t.Fatalf("second revoke: err = %v", err)
	}
	if err := Revoke(file, "ops"); err == nil || !strings.Contains(err.Error(), "only name") {
		t.Fatalf("last name: err = %v", err)
	}
}

func TestRevokeReadOnly(t *testing.T) {
	file := readOnlyTokens(t, "human=x\nweb=w\n")
	err := Revoke(file, "web")
	if err == nil || !strings.Contains(err.Error(), "read-only") || !strings.Contains(err.Error(), "Secret") {
		t.Fatalf("err = %v", err)
	}
}

// The operator cannot be invited again, so removing it would be one-way.
func TestRevokeRefusesOperator(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(file, []byte("human=x\nweb=w\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Revoke(file, "human")
	if err == nil || !strings.Contains(err.Error(), "token -name human -rotate") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := localserver.LookupToken(file, "human"); !ok {
		t.Fatal("human was removed")
	}
}
