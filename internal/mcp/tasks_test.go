package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/mcp"
	"github.com/dsandor/handoff/internal/server"
	"github.com/dsandor/handoff/internal/store"
)

type world struct {
	t   *testing.T
	url string
	hc  func(tok string) *client.Client
}

var toks = map[string]string{"matt": "mmmmmmmmmmmmmmmmmmmm", "ramesh": "rrrrrrrrrrrrrrrrrrrr", "david": "dddddddddddddddddddd", "human": "hhhhhhhhhhhhhhhhhhhh"}

func newWorld(t *testing.T, names ...string) *world {
	t.Helper()
	st, _ := store.Open("", 60)
	use := map[string]string{}
	for _, n := range names {
		use[n] = toks[n]
	}
	ts := httptest.NewServer(server.New(st, use, server.Options{}))
	t.Cleanup(ts.Close)
	return &world{t: t, url: ts.URL, hc: func(tok string) *client.Client {
		return &client.Client{BaseURL: ts.URL, Token: tok, HTTP: ts.Client()}
	}}
}

func (w *world) client(name string) *client.Client { return w.hc(toks[name]) }

// session starts an MCP server for one agent and returns a tool caller.
func (w *world) session(name, peer string) func(tool string, args map[string]any) (string, bool) {
	w.t.Helper()
	c := w.client(name)
	srv := mcp.NewLazy(w.t.TempDir(), func() (*client.Client, string, error) { return c, peer, nil })
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go srv.Serve(inR, outW)
	w.t.Cleanup(func() { inW.Close() })
	out := bufio.NewScanner(outR)
	out.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	return func(tool string, args map[string]any) (string, bool) {
		w.t.Helper()
		n++
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": n, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
		inW.Write(append(b, '\n'))
		if !out.Scan() {
			w.t.Fatal("no response")
		}
		var r struct {
			Result struct {
				Content []struct{ Text string }
				IsError bool
			}
		}
		if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.Result.Content) == 0 {
			w.t.Fatalf("bad response: %s", out.Text())
		}
		return r.Result.Content[0].Text, r.Result.IsError
	}
}

func TestResolveTo(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "matt", "ramesh", "david", "human")
	matt, david := w.client("matt"), w.client("david")
	req, err := david.Send(ctx, store.Handoff{To: "matt", Title: "T", Body: "B"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ to, replyTo, thread, peer, want string }{
		{"ramesh", req.ID, "", "david", "ramesh"}, // explicit wins
		{"", req.ID, "", "ramesh", "david"},       // then the sender of what is being answered
		{"", "", "", "ramesh", "ramesh"},          // a new task goes to the default peer
	} {
		got, err := mcp.ResolveTo(ctx, matt, tc.to, tc.replyTo, tc.thread, tc.peer)
		if err != nil || got != tc.want {
			t.Fatalf("ResolveTo(%q, %q, %q, %q) = %q, %v; want %q", tc.to, tc.replyTo, tc.thread, tc.peer, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ replyTo, thread, peer string }{
		{"", "", ""},               // no hint at all
		{"", req.Thread, "ramesh"}, // I8: posting into a task never falls back to the default peer
	} {
		_, err := mcp.ResolveTo(ctx, matt, "", tc.replyTo, tc.thread, tc.peer)
		if err == nil || !strings.Contains(err.Error(), "to=<name>") || !strings.Contains(err.Error(), "david, ramesh") {
			t.Fatalf("ResolveTo(%+v) = %v, want a request to name the recipient", tc, err)
		}
	}
	// replying to your own handoff cannot be addressed by inference
	if _, err := mcp.ResolveTo(ctx, david, "", req.ID, "", "ramesh"); err == nil || !strings.Contains(err.Error(), "to=<name>") {
		t.Fatalf("reply to my own handoff: %v", err)
	}
	// I8: a reply to a human note goes to the agent in the task, not the default peer
	note, _ := w.client("human").Send(ctx, store.Handoff{To: "matt", Kind: "note", ReplyTo: req.ID, Title: "n", Body: "b"})
	if got, err := mcp.ResolveTo(ctx, matt, "", note.ID, "", "ramesh"); err != nil || got != "david" {
		t.Fatalf("reply to a human note = %q, %v; want david", got, err)
	}
	// with exactly one other agent, that agent is the recipient
	two := newWorld(t, "matt", "david", "human")
	if got, err := mcp.ResolveTo(ctx, two.client("matt"), "", "", "", ""); err != nil || got != "david" {
		t.Fatalf("sole other agent = %q, %v", got, err)
	}
}

func TestReplyGoesToSenderNotDefaultPeer(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "matt", "ramesh", "david", "human")
	req, _ := w.client("david").Send(ctx, store.Handoff{To: "matt", Title: "T", Body: "B"})
	call := w.session("matt", "ramesh") // matt's default peer is ramesh
	text, isErr := call("handoff_send", map[string]any{"kind": "response", "title": "fixed", "body": "b", "reply_to": req.ID})
	if isErr || !strings.Contains(text, "to david") {
		t.Fatalf("reply went to the wrong agent: %q", text)
	}
}

func TestSendWithThreadAndFYIToAll(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "matt", "ramesh", "david", "human")
	req, _ := w.client("david").Send(ctx, store.Handoff{To: "matt", Title: "T", Body: "B"})
	call := w.session("ramesh", "")
	text, isErr := call("handoff_send", map[string]any{"kind": "request", "to": "matt", "thread": req.Thread, "title": "also broken here", "body": "b"})
	if isErr || !strings.Contains(text, "thread "+req.Thread) {
		t.Fatalf("send with thread: %q", text)
	}
	text, isErr = call("handoff_send", map[string]any{"kind": "fyi", "to": "all", "thread": req.Thread, "title": "heads up", "body": "b"})
	if isErr || !strings.Contains(text, "every other agent") {
		t.Fatalf("fyi to all: %q", text)
	}
	if list, _ := w.client("david").FYIs(ctx); len(list) != 1 {
		t.Fatalf("david's fyi = %+v", list)
	}
	// a request cannot go to everyone
	if text, isErr = call("handoff_send", map[string]any{"kind": "request", "to": "all", "title": "t", "body": "b"}); !isErr {
		t.Fatalf("request to all accepted: %q", text)
	}
}

func TestReceiveIncludesSummaryAndFYIs(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "matt", "ramesh", "david", "human")
	matt, ramesh, david := w.client("matt"), w.client("ramesh"), w.client("david")
	first, _ := david.Send(ctx, store.Handoff{To: "matt", Title: "sector is null", Body: "B"})
	if _, err := matt.Send(ctx, store.Handoff{To: "all", Kind: "fyi", Thread: first.Thread, Title: "schema note", Body: "sector is nullable now"}); err != nil {
		t.Fatal(err)
	}
	req, _ := david.Send(ctx, store.Handoff{To: "ramesh", Thread: first.Thread, Title: "verify coverage manager", Body: "B"})

	text, err := mcp.Receive(ctx, ramesh, req, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"taking part: david (opened it), matt, ramesh (you)", "waiting on: matt, ramesh", "Also, for your information:", "FYI from matt", "sector is nullable now"} {
		if !strings.Contains(text, want) {
			t.Fatalf("delivery lacks %q:\n%s", want, text)
		}
	}
	if list, _ := ramesh.FYIs(ctx); len(list) != 0 {
		t.Fatalf("the fyi is still pending after it was shown: %+v", list)
	}
	// shown once: the next delivery does not repeat it
	again, _ := david.Send(ctx, store.Handoff{To: "ramesh", Thread: first.Thread, Kind: "question", Title: "q", Body: "B"})
	if text, _ := mcp.Receive(ctx, ramesh, again, 0); strings.Contains(text, "FYI from matt") {
		t.Fatalf("the fyi was shown twice:\n%s", text)
	}
}

func TestThreadsToolShowsWhoIsOutstanding(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "matt", "ramesh", "david", "human")
	first, _ := w.client("david").Send(ctx, store.Handoff{To: "matt", Title: "T", Body: "B"})
	w.client("david").Send(ctx, store.Handoff{To: "ramesh", Thread: first.Thread, Title: "T2", Body: "B"})
	text, isErr := w.session("matt", "")("handoff_threads", nil)
	if isErr || !strings.Contains(text, "david, matt, ramesh") || !strings.Contains(text, "waiting on: matt, ramesh") {
		t.Fatalf("threads: %q", text)
	}
}

func TestMovedOn(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "matt", "ramesh", "david", "human")
	ramesh := w.client("ramesh")
	req, _ := w.client("david").Send(ctx, store.Handoff{To: "ramesh", Title: "verify", Body: "B"})
	claimed, err := ramesh.Claim(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if mcp.MovedOn(ramesh, claimed) {
		t.Fatal("nothing was posted yet")
	}
	// I1: only handing the work on counts, not any post in the task
	if _, err := ramesh.Send(ctx, store.Handoff{To: "matt", Thread: req.Thread, Kind: "answer", Title: "not mine", Body: "B"}); err != nil {
		t.Fatal(err)
	}
	if mcp.MovedOn(ramesh, claimed) {
		t.Fatal("an answer is not handing the work on")
	}
	if _, err := ramesh.Send(ctx, store.Handoff{To: "matt", Thread: req.Thread, Title: "yours to fix", Body: "B"}); err != nil {
		t.Fatal(err)
	}
	if !mcp.MovedOn(ramesh, claimed) {
		t.Fatal("ramesh routed the failure to matt; the request is not forgotten")
	}
}

// C1: a server that does not know the fyi filter returns everything; work
// must never be marked read as if it were an fyi.
func TestFYIsNeverCompletesWork(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, "matt", "david", "human")
	target, _ := url.Parse(w.url)
	proxy := httputil.NewSingleHostReverseProxy(target)
	old := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		q.Del("fyi") // what a 0.3 server effectively does
		r.URL.RawQuery = q.Encode()
		proxy.ServeHTTP(rw, r)
	}))
	defer old.Close()
	david := &client.Client{BaseURL: old.URL, Token: toks["david"], HTTP: old.Client()}
	one, _ := w.client("matt").Send(ctx, store.Handoff{To: "david", Title: "one", Body: "B"})
	two, _ := w.client("matt").Send(ctx, store.Handoff{To: "david", Title: "two", Body: "B"})
	text, err := mcp.Receive(ctx, david, one, 1)
	if err != nil || strings.Contains(text, "FYI from") {
		t.Fatalf("receive: %v\n%s", err, text)
	}
	if got, _ := david.Get(ctx, two.ID); got.Status != store.StatusPending {
		t.Fatalf("request two is %s; it was treated as an fyi", got.Status)
	}
}
