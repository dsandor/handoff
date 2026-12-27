package hook_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/format"
	"github.com/dsandor/handoff/internal/hook"
	"github.com/dsandor/handoff/internal/mcp"
	"github.com/dsandor/handoff/internal/server"
	"github.com/dsandor/handoff/internal/store"
)

// mcpSession drives the MCP server over pipes the way Claude Code would.
type mcpSession struct {
	in  *io.PipeWriter
	out *bufio.Scanner
	n   int
}

func newSession(c *client.Client, peer, dir string) *mcpSession {
	os.Setenv("HANDOFF_PEER", peer)
	os.Setenv("HANDOFF_PROJECT_DIR", dir)
	srv := mcp.New(c)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go srv.Serve(inR, outW)
	s := &mcpSession{in: inW, out: bufio.NewScanner(outR)}
	s.out.Buffer(make([]byte, 1<<20), 1<<20)
	return s
}

func (s *mcpSession) rpc(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	s.n++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": s.n, "method": method, "params": params})
	s.in.Write(append(b, '\n'))
	if !s.out.Scan() {
		t.Fatal("no response")
	}
	var r map[string]any
	json.Unmarshal(s.out.Bytes(), &r)
	if r["error"] != nil {
		t.Fatalf("%s error: %v", method, r["error"])
	}
	return r["result"].(map[string]any)
}

func (s *mcpSession) tool(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	r := s.rpc(t, "tools/call", map[string]any{"name": name, "arguments": args})
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if r["isError"] == true {
		t.Fatalf("%s failed: %s", name, text)
	}
	return text
}

func runStop(t *testing.T, tok, dir string) map[string]any {
	t.Helper()
	os.Setenv("HANDOFF_TOKEN", tok)
	var out bytes.Buffer
	hook.Stop(strings.NewReader(fmt.Sprintf(`{"cwd":%q,"stop_hook_active":true}`, dir)), &out)
	if out.Len() == 0 {
		return nil
	}
	var r map[string]any
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("hook output not json: %s", out.String())
	}
	return r
}

func TestTwoAgentLoop(t *testing.T) {
	st, _ := store.Open("", 30)
	ts := httptest.NewServer(server.New(st, map[string]string{"api": "aaaaaaaaaaaaaaaaaaaa", "web": "bbbbbbbbbbbbbbbbbbbb"}, server.Options{}))
	defer ts.Close()
	os.Setenv("HANDOFF_URL", ts.URL)
	os.Setenv("HANDOFF_STOP_WAIT", "3")
	apiDir, webDir := t.TempDir(), t.TempDir()
	apiC := &client.Client{BaseURL: ts.URL, Token: "aaaaaaaaaaaaaaaaaaaa", HTTP: ts.Client()}
	webC := &client.Client{BaseURL: ts.URL, Token: "bbbbbbbbbbbbbbbbbbbb", HTTP: ts.Client()}

	api := newSession(apiC, "web", apiDir)
	init := api.rpc(t, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if init["serverInfo"].(map[string]any)["name"] != "handoff" {
		t.Fatal("bad initialize")
	}
	if n := len(api.rpc(t, "tools/list", nil)["tools"].([]any)); n != 10 {
		t.Fatalf("expected 10 tools, got %d", n)
	}

	// Both sides turn autopilot on.
	api.tool(t, "handoff_autopilot", map[string]any{"enabled": true})
	format.SetAutopilot(webDir, true)

	// API agent sends work, then "stops"; its Stop hook waits for the reply.
	sent := api.tool(t, "handoff_send", map[string]any{"kind": "request", "title": "Add nickname to UserDTO", "body": "Contract v2: `nickname` string, optional.", "refs": []string{"api@abc123"}})
	if !strings.Contains(sent, "Sent h_") {
		t.Fatal(sent)
	}

	// Web agent's Stop hook picks the request up and blocks with it.
	r := runStop(t, "bbbbbbbbbbbbbbbbbbbb", webDir)
	if r["decision"] != "block" || !strings.Contains(r["reason"].(string), "Add nickname to UserDTO") {
		t.Fatalf("web stop hook should deliver the handoff: %v", r)
	}
	pend, _ := webC.Inbox(context.Background(), "claimed", 0)
	if len(pend) != 1 {
		t.Fatalf("handoff should be claimed by web, got %d", len(pend))
	}
	reqID := pend[0].ID

	// Web agent forgets to reply and tries to stop: nagged once.
	r = runStop(t, "bbbbbbbbbbbbbbbbbbbb", webDir)
	if r["decision"] != "block" || !strings.Contains(r["reason"].(string), "have not replied") {
		t.Fatalf("expected nag: %v", r)
	}

	// Web agent replies via MCP.
	web := newSession(webC, "api", webDir)
	web.tool(t, "handoff_send", map[string]any{"kind": "response", "reply_to": reqID, "title": "UI shows nickname", "body": "Done; please expose it on GET /users/:id."})

	// API's Stop hook delivers the response.
	r = runStop(t, "aaaaaaaaaaaaaaaaaaaa", apiDir)
	if r["decision"] != "block" || !strings.Contains(r["reason"].(string), "UI shows nickname") {
		t.Fatalf("api stop hook should deliver response: %v", r)
	}
	resp, _ := apiC.Inbox(context.Background(), "claimed", 0)

	// API closes the thread with done.
	os.Setenv("HANDOFF_PEER", "web")
	api.tool(t, "handoff_send", map[string]any{"kind": "done", "reply_to": resp[0].ID, "title": "Shipped", "body": "Both sides merged."})

	r = runStop(t, "bbbbbbbbbbbbbbbbbbbb", webDir)
	if r["decision"] != "block" || !strings.Contains(r["reason"].(string), "closed this thread") {
		t.Fatalf("web should get done: %v", r)
	}
	if format.AutopilotOn(webDir) {
		t.Fatal("done should turn autopilot off")
	}
	// Now the web agent may stop: autopilot off -> no output.
	if r = runStop(t, "bbbbbbbbbbbbbbbbbbbb", webDir); r != nil {
		t.Fatalf("expected silent stop, got %v", r)
	}

	// API side times out waiting (nothing pending) and is allowed to stop.
	start := time.Now()
	r = runStop(t, "aaaaaaaaaaaaaaaaaaaa", apiDir)
	if r["decision"] != nil || time.Since(start) < 2*time.Second {
		t.Fatalf("expected timeout allow-stop: %v", r)
	}

	// SessionStart reports pending work.
	webC.Send(context.Background(), store.Handoff{To: "api", Title: "new thing", Body: "x"})
	os.Setenv("HANDOFF_TOKEN", "aaaaaaaaaaaaaaaaaaaa")
	var out bytes.Buffer
	hook.SessionStart(strings.NewReader(fmt.Sprintf(`{"cwd":%q}`, apiDir)), &out)
	if !strings.Contains(out.String(), "new thing") {
		t.Fatalf("session start: %s", out.String())
	}
}

func noHandoffEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HANDOFF_URL", "HANDOFF_TOKEN", "HANDOFF_PEER", "HANDOFF_AUTOPILOT"} {
		t.Setenv(k, "")
	}
	t.Setenv("HANDOFF_HOME", t.TempDir())
}

// In a repo that was never set up, hooks must be silent and fast.
func TestHooksQuietWhenNotSetUp(t *testing.T) {
	noHandoffEnv(t)
	dir := t.TempDir()
	in := fmt.Sprintf(`{"cwd":%q}`, dir)
	start := time.Now()
	var out bytes.Buffer
	hook.Stop(strings.NewReader(in), &out)
	hook.SessionStart(strings.NewReader(in), &out)
	if out.Len() != 0 {
		t.Fatalf("hooks wrote output: %s", out.String())
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("hooks took %v", d)
	}
}

// Autopilot on but no settings: say why, don't wait.
func TestStopExplainsWhenNotSetUp(t *testing.T) {
	noHandoffEnv(t)
	dir := t.TempDir()
	format.SetAutopilot(dir, true)
	var out bytes.Buffer
	hook.Stop(strings.NewReader(fmt.Sprintf(`{"cwd":%q}`, dir)), &out)
	if !strings.Contains(out.String(), "run /handoff:setup") {
		t.Fatalf("output = %q", out.String())
	}
}

// Settings come from .handoff/config.json when the environment has none.
func TestStopReadsConfigFile(t *testing.T) {
	st, _ := store.Open("", 30)
	ts := httptest.NewServer(server.New(st, map[string]string{"api": "aaaaaaaaaaaaaaaaaaaa", "web": "bbbbbbbbbbbbbbbbbbbb"}, server.Options{}))
	defer ts.Close()
	noHandoffEnv(t)
	t.Setenv("HANDOFF_STOP_WAIT", "3")
	apiC := &client.Client{BaseURL: ts.URL, Token: "aaaaaaaaaaaaaaaaaaaa", HTTP: ts.Client()}
	if _, err := apiC.Send(context.Background(), store.Handoff{To: "web", Kind: "request", Title: "From the file", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	webDir := t.TempDir()
	if err := config.Save(webDir, config.Config{URL: ts.URL, Token: "bbbbbbbbbbbbbbbbbbbb", Name: "web", Peer: "api"}); err != nil {
		t.Fatal(err)
	}
	format.SetAutopilot(webDir, true)

	var start bytes.Buffer
	hook.SessionStart(strings.NewReader(fmt.Sprintf(`{"cwd":%q}`, webDir)), &start)
	if !strings.Contains(start.String(), "From the file") {
		t.Fatalf("session-start output = %q", start.String())
	}
	var out bytes.Buffer
	hook.Stop(strings.NewReader(fmt.Sprintf(`{"cwd":%q,"stop_hook_active":true}`, webDir)), &out)
	if !strings.Contains(out.String(), `"decision":"block"`) || !strings.Contains(out.String(), "From the file") {
		t.Fatalf("stop output = %q", out.String())
	}
}
