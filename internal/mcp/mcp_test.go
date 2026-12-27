package mcp_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/mcp"
	"github.com/dsandor/handoff/internal/server"
	"github.com/dsandor/handoff/internal/store"
)

// A session that started before setup must work after it, without a restart.
func TestToolsWorkAfterSetup(t *testing.T) {
	st, _ := store.Open("", 30)
	ts := httptest.NewServer(server.New(st, map[string]string{"api": "aaaaaaaaaaaaaaaaaaaa", "web": "bbbbbbbbbbbbbbbbbbbb"}, server.Options{}))
	defer ts.Close()

	var mu sync.Mutex
	var c *client.Client
	srv := mcp.NewLazy(t.TempDir(), func() (*client.Client, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if c == nil {
			return nil, "", config.ErrNotSetUp
		}
		return c, "web", nil
	})
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go srv.Serve(inR, outW)
	out := bufio.NewScanner(outR)
	out.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		n++
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": n, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		inW.Write(append(b, '\n'))
		if !out.Scan() {
			t.Fatal("no response")
		}
		var r struct {
			Result struct {
				Content []struct{ Text string }
				IsError bool
			}
		}
		if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.Result.Content) == 0 {
			t.Fatalf("bad response: %s", out.Text())
		}
		return r.Result.Content[0].Text, r.Result.IsError
	}

	text, isErr := call("handoff_peers", nil)
	if !isErr || !strings.Contains(text, "run /handoff:setup") {
		t.Fatalf("before setup: isError=%v text=%q", isErr, text)
	}

	mu.Lock()
	c = &client.Client{BaseURL: ts.URL, Token: "aaaaaaaaaaaaaaaaaaaa", HTTP: ts.Client()}
	mu.Unlock()

	text, isErr = call("handoff_peers", nil)
	if isErr || !strings.Contains(text, "web") {
		t.Fatalf("after setup: isError=%v text=%q", isErr, text)
	}
	// The peer comes from the resolver too: no "to" needed.
	text, isErr = call("handoff_send", map[string]any{"kind": "request", "title": "T", "body": "B"})
	if isErr || !strings.Contains(text, "Sent h_") {
		t.Fatalf("send: isError=%v text=%q", isErr, text)
	}
}
