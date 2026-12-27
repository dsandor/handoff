package hook_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/format"
	"github.com/dsandor/handoff/internal/hook"
	"github.com/dsandor/handoff/internal/mcp"
	"github.com/dsandor/handoff/internal/server"
	"github.com/dsandor/handoff/internal/store"
)

// agent is one developer's Claude Code session: a project directory with its
// own settings file, an MCP session, and the hooks run against that directory.
type agent struct {
	t    *testing.T
	name string
	dir  string
	c    *client.Client
	in   *io.PipeWriter
	out  *bufio.Scanner
	n    int
}

var teamTokens = map[string]string{"matt": "mmmmmmmmmmmmmmmmmmmm", "ramesh": "rrrrrrrrrrrrrrrrrrrr", "david": "dddddddddddddddddddd", "human": "hhhhhhhhhhhhhhhhhhhh"}

// team starts a server and one agent per name, each with autopilot on.
func team(t *testing.T, names ...string) map[string]*agent {
	t.Helper()
	noHandoffEnv(t)
	t.Setenv("HANDOFF_STOP_WAIT", "2")
	st, _ := store.Open("", 60)
	toks := map[string]string{"human": teamTokens["human"]}
	for _, n := range names {
		toks[n] = teamTokens[n]
	}
	ts := httptest.NewServer(server.New(st, toks, server.Options{}))
	t.Cleanup(ts.Close)
	out := map[string]*agent{}
	for _, n := range names {
		a := &agent{t: t, name: n, dir: t.TempDir(), c: &client.Client{BaseURL: ts.URL, Token: toks[n], HTTP: ts.Client()}}
		if err := config.Save(a.dir, config.Config{URL: ts.URL, Token: toks[n], Name: n}); err != nil { // no default peer
			t.Fatal(err)
		}
		if err := format.SetAutopilot(a.dir, true); err != nil {
			t.Fatal(err)
		}
		c := a.c
		srv := mcp.NewLazy(a.dir, func() (*client.Client, string, error) { return c, "", nil })
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		go srv.Serve(inR, outW)
		t.Cleanup(func() { inW.Close() })
		a.in, a.out = inW, bufio.NewScanner(outR)
		a.out.Buffer(make([]byte, 1<<20), 1<<20)
		out[n] = a
	}
	return out
}

// call runs a tool and returns its text and whether it reported an error.
func (a *agent) call(name string, args map[string]any) (string, bool) {
	a.t.Helper()
	a.n++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": a.n, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	a.in.Write(append(b, '\n'))
	if !a.out.Scan() {
		a.t.Fatal("no response")
	}
	var r struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if err := json.Unmarshal(a.out.Bytes(), &r); err != nil || len(r.Result.Content) == 0 {
		a.t.Fatalf("bad response: %s", a.out.Text())
	}
	return r.Result.Content[0].Text, r.Result.IsError
}

// send sends a handoff through the MCP tool and returns its id.
func (a *agent) send(args map[string]any) string {
	a.t.Helper()
	text, isErr := a.call("handoff_send", args)
	if isErr {
		a.t.Fatalf("%s: handoff_send failed: %s", a.name, text)
	}
	return idIn(a.t, text, "Sent ")
}

func idIn(t *testing.T, text, after string) string {
	t.Helper()
	i := strings.Index(text, after+"h_")
	if i < 0 {
		t.Fatalf("no handoff id after %q in:\n%s", after, text)
	}
	rest := text[i+len(after):]
	if j := strings.IndexAny(rest, " \n`"); j > 0 {
		rest = rest[:j]
	}
	return rest
}

// stop runs the Stop hook the way Claude Code does when the agent ends a
// turn, and returns what the hook feeds back ("" if it lets the turn end).
func (a *agent) stop() string {
	a.t.Helper()
	var out bytes.Buffer
	hook.Stop(strings.NewReader(fmt.Sprintf(`{"cwd":%q,"stop_hook_active":true}`, a.dir)), &out)
	var r struct{ Decision, Reason string }
	if out.Len() > 0 {
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			a.t.Fatalf("hook output not json: %s", out.String())
		}
	}
	if r.Decision != "block" {
		if out.Len() > 0 {
			a.t.Logf("%s's stop hook did not block: %s", a.name, out.String())
		}
		return ""
	}
	return r.Reason
}

// received returns the id of the handoff a Stop hook delivered.
func received(t *testing.T, text string) string { return idIn(t, text, "# Handoff ") }

func mustContain(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Fatalf("missing %q in:\n%s", w, text)
		}
	}
}

// Three developers' agents fix a break that crosses all three systems, then
// close the task only once everyone has confirmed against the last change.
func TestThreeAgentLoop(t *testing.T) {
	ctx := context.Background()
	tm := team(t, "matt", "ramesh", "david")
	matt, ramesh, david := tm["matt"], tm["ramesh"], tm["david"]

	// 1. david's ranking tool fails on matt's data. david opens the task.
	david.send(map[string]any{"to": "matt", "kind": "request", "title": "ranking fails: sector is null", "body": "idea ranking breaks on NULL sector in v_holdings"})

	// 2. matt receives it, fixes the view, reports the change and tells everyone.
	got := matt.stop()
	mustContain(t, got, "ranking fails: sector is null", `to: "david"`)
	req1 := received(t, got)
	matt.send(map[string]any{"kind": "response", "reply_to": req1, "title": "sector backfilled", "body": "backfilled sector; 0 NULL rows"})
	thread := func() string {
		list, _ := david.c.Threads(ctx)
		if len(list) != 1 {
			t.Fatalf("threads = %+v", list)
		}
		return list[0].ID
	}()
	if text, isErr := matt.call("handoff_send", map[string]any{"to": "all", "kind": "fyi", "thread": thread, "title": "v_holdings.sector is now NOT NULL", "body": "unknown sectors are 'Unclassified'"}); isErr {
		t.Fatal(text)
	}

	// 3. david gets the change (and the fyi), passes locally, and asks ramesh
	//    to verify the coverage manager against it.
	got = david.stop()
	mustContain(t, got, "matt reports a change", "Also, for your information:", "Unclassified")
	david.send(map[string]any{"to": "ramesh", "kind": "request", "thread": thread, "title": "verify coverage manager against the sector change", "body": "run the upload and watchlist suites"})

	// 4. ramesh joins late: the delivery carries the state of the task and
	//    matt's fyi. ramesh finds a failure and decides it is matt's to fix.
	got = ramesh.stop()
	mustContain(t, got, "taking part: david (opened it), matt, ramesh (you)", "waiting on: ramesh", "FYI from matt", `thread: "`+thread+`"`)
	ramesh.send(map[string]any{"to": "matt", "kind": "request", "thread": thread, "title": "upload rejects 'Unclassified'", "body": "sector enum in the data contract lacks Unclassified; evidence: test_upload_sector"})

	// 5. david cannot close: work is still open, and the refusal says whose.
	text, isErr := david.call("handoff_send", map[string]any{"to": "matt", "kind": "done", "thread": thread, "title": "done", "body": "ranking passes"})
	if !isErr || !strings.Contains(text, "cannot close task") || !strings.Contains(text, "ramesh") || !strings.Contains(text, "matt") {
		t.Fatalf("an early done was not refused properly: isError=%v %s", isErr, text)
	}

	// 6. matt fixes the contract and reports to ramesh, who found it.
	got = matt.stop()
	mustContain(t, got, "upload rejects 'Unclassified'", `to: "ramesh"`)
	matt.send(map[string]any{"kind": "response", "reply_to": received(t, got), "title": "contract v3 adds Unclassified", "body": "published contract v3"})

	// 7. ramesh re-tests everything and reports to the opener.
	got = ramesh.stop()
	mustContain(t, got, "matt reports a change", `kind: "verified"`, `to: "david"`)
	ramesh.send(map[string]any{"to": "david", "kind": "verified", "reply_to": received(t, got), "title": "coverage manager passes", "body": "upload + watchlist suites green against contract v3"})
	if left, _ := ramesh.c.Inbox(ctx, "claimed", 0); len(left) != 0 {
		t.Fatalf("ramesh still has claimed handoffs after reporting verified: %+v", left)
	}

	// 8. david is told everyone has confirmed, and closes.
	got = david.stop()
	mustContain(t, got, "ramesh confirms the whole system passes", "nobody else is outstanding", `kind: "done"`)
	david.send(map[string]any{"kind": "done", "reply_to": received(t, got), "title": "ranking, coverage manager and data all pass", "body": "ranking suite green against contract v3"})

	// 9. both of the others hear about the close, and their autopilot stops.
	for _, a := range []*agent{matt, ramesh} {
		got = a.stop()
		mustContain(t, got, "david closed this task", "Autopilot has been turned OFF")
		if format.AutopilotOn(a.dir) {
			t.Fatalf("%s's autopilot is still on after the task closed", a.name)
		}
	}

	sum, err := david.c.ThreadSummary(ctx, thread)
	if err != nil || sum.Status != store.ThreadDone || strings.Join(sum.Participants, ",") != "david,matt,ramesh" || sum.Hop != 6 {
		t.Fatalf("final summary = %+v, %v", sum, err)
	}
	for _, a := range []*agent{matt, ramesh, david} {
		for _, status := range []string{"pending", "claimed"} {
			if left, _ := a.c.Inbox(ctx, status, 0); len(left) != 0 {
				t.Fatalf("%s still has %s handoffs: %+v", a.name, status, left)
			}
		}
	}
}

func TestDoneKeepsAutopilotWithOtherOpenTask(t *testing.T) {
	tm := team(t, "matt", "david")
	matt, david := tm["matt"], tm["david"]
	// two tasks between the same agents; matt answers both
	for _, title := range []string{"first", "second"} {
		david.send(map[string]any{"to": "matt", "kind": "request", "title": title, "body": "b"})
	}
	got := matt.stop()
	first := received(t, got)
	matt.send(map[string]any{"kind": "response", "reply_to": first, "title": "r", "body": "b"})
	david.send(map[string]any{"kind": "done", "reply_to": received(t, david.stop()), "title": "d", "body": "b"})

	got = matt.stop() // the close comes first, ahead of the older second request
	mustContain(t, got, "david closed this task")
	if !format.AutopilotOn(matt.dir) || strings.Contains(got, "turned OFF") {
		t.Fatalf("autopilot went off although matt still has an open task:\n%s", got)
	}
	mustContain(t, got, "Autopilot stays ON")
	mustContain(t, matt.stop(), "second") // and the other task's work still arrives
}

func TestNeedsHumanAlwaysStopsAutopilot(t *testing.T) {
	tm := team(t, "matt", "david")
	matt, david := tm["matt"], tm["david"]
	for _, title := range []string{"first", "second"} {
		david.send(map[string]any{"to": "matt", "kind": "request", "title": title, "body": "b"})
	}
	matt.send(map[string]any{"kind": "needs_human", "reply_to": received(t, matt.stop()), "title": "need a decision", "body": "b"})
	got := david.stop()
	mustContain(t, got, "matt asked for a human", "Autopilot has been turned OFF")
	if format.AutopilotOn(david.dir) {
		t.Fatal("autopilot is still on after a person was asked for")
	}
}

func TestSessionStartShowsFYIs(t *testing.T) {
	ctx := context.Background()
	tm := team(t, "matt", "david")
	matt, david := tm["matt"], tm["david"]
	matt.send(map[string]any{"to": "david", "kind": "fyi", "title": "heads up", "body": "the nightly load moves to 02:00"})
	var out bytes.Buffer
	hook.SessionStart(strings.NewReader(fmt.Sprintf(`{"cwd":%q}`, david.dir)), &out)
	mustContain(t, out.String(), "FYI from matt", "the nightly load moves to 02:00")
	if strings.Contains(out.String(), "handoff_wait") {
		t.Fatalf("an fyi alone told the agent to start work:\n%s", out.String())
	}
	if left, _ := david.c.FYIs(ctx); len(left) != 0 {
		t.Fatalf("the fyi is still pending: %+v", left)
	}
	out.Reset()
	hook.SessionStart(strings.NewReader(fmt.Sprintf(`{"cwd":%q}`, david.dir)), &out)
	if out.Len() != 0 {
		t.Fatalf("second session start repeated it: %s", out.String())
	}
}
