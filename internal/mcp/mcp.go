// Package mcp is a minimal stdio MCP server (JSON-RPC 2.0, newline-delimited)
// exposing handoff tools to Claude Code.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/format"
	"github.com/dsandor/handoff/internal/store"
)

const version = "0.2.0"

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server serves MCP over stdio.
type Server struct {
	resolve Resolver
	dir     string

	wmu     sync.Mutex
	out     io.Writer
	cmu     sync.Mutex
	cancels map[string]context.CancelFunc
}

// Resolver returns the client and default peer to use for one tool call.
type Resolver func() (c *client.Client, peer string, err error)

// NewLazy creates the MCP server for the project at dir. r runs on every
// tool call, so a session that started before `handoff setup` works after it.
func NewLazy(dir string, r Resolver) *Server {
	return &Server{resolve: r, dir: dir, cancels: map[string]context.CancelFunc{}}
}

// New creates the MCP server with a fixed client. c may be nil (tools then
// report a config error).
func New(c *client.Client) *Server {
	peer := os.Getenv("HANDOFF_PEER")
	return NewLazy(format.ProjectDir(), func() (*client.Client, string, error) {
		if c == nil {
			return nil, "", config.ErrNotSetUp
		}
		return c, peer, nil
	})
}

// Serve reads requests from in and writes responses to out until EOF.
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	s.out = out
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var wg sync.WaitGroup
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			s.write(rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "parse error"}})
			continue
		}
		wg.Add(1)
		go func() { defer wg.Done(); s.handle(req) }()
	}
	wg.Wait()
	return sc.Err()
}

func (s *Server) write(r rpcResp) {
	b, _ := json.Marshal(r)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.out.Write(append(b, '\n'))
}

func (s *Server) handle(req rpcReq) {
	isNotification := len(req.ID) == 0
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = "2025-06-18"
		}
		s.write(rpcResp{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "handoff", "version": version},
			"instructions":    "Tools for handing work back and forth with a peer agent working in another repository. Use handoff_wait to receive work and handoff_send to reply.",
		}})
	case "ping":
		s.write(rpcResp{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "tools/list":
		s.write(rpcResp{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": tools()}})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			s.write(rpcResp{JSONRPC: "2.0", ID: req.ID, Error: &rpcErr{-32602, "bad params"}})
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		key := string(req.ID)
		s.cmu.Lock()
		s.cancels[key] = cancel
		s.cmu.Unlock()
		text, err := s.call(ctx, p.Name, p.Arguments)
		s.cmu.Lock()
		delete(s.cancels, key)
		s.cmu.Unlock()
		cancel()
		res := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
		if err != nil {
			res = map[string]any{"content": []map[string]any{{"type": "text", "text": "Error: " + err.Error()}}, "isError": true}
		}
		s.write(rpcResp{JSONRPC: "2.0", ID: req.ID, Result: res})
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		_ = json.Unmarshal(req.Params, &p)
		s.cmu.Lock()
		if c, ok := s.cancels[string(p.RequestID)]; ok {
			c()
		}
		s.cmu.Unlock()
	default:
		if !isNotification {
			s.write(rpcResp{JSONRPC: "2.0", ID: req.ID, Error: &rpcErr{-32601, "method not found: " + req.Method}})
		}
	}
}

func tools() []map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	obj := func(props map[string]any, req ...string) map[string]any {
		o := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			o["required"] = req
		}
		return o
	}
	return []map[string]any{
		{
			"name":        "handoff_send",
			"description": "Send a handoff to the peer agent. Use reply_to when answering a handoff you received (this also marks it completed). The body is markdown and must be self-contained: what changed, the contract change, exactly what the peer must do, and how to verify. Never include credentials; the server rejects handoffs that contain secret-looking text.",
			"inputSchema": obj(map[string]any{
				"to":       str("Recipient agent name. Defaults to HANDOFF_PEER."),
				"kind":     map[string]any{"type": "string", "enum": []string{"request", "response", "question", "done", "needs_human"}, "description": "request = new work for the peer (a new thread must start with this); response = my side is done and verified; question = I'm blocked on the peer; done = I opened this thread and have verified the result, close it; needs_human = stop the loop and get a person."},
				"title":    str("Short summary line."),
				"body":     str("Full markdown handoff document."),
				"reply_to": str("ID of the handoff you are answering, if any."),
				"refs":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Branches, commit SHAs, PR links, contract file paths/versions."},
			}, "title", "body", "kind"),
		},
		{
			"name":        "handoff_wait",
			"description": "Block until a handoff addressed to me arrives (or the timeout passes), claim the oldest one, and return it with instructions. Call again if it times out and you are still expecting a reply.",
			"inputSchema": obj(map[string]any{
				"timeout_seconds": map[string]any{"type": "integer", "description": "How long to wait, 1-600. Default 300."},
			}),
		},
		{
			"name":        "handoff_inbox",
			"description": "List handoffs addressed to me without claiming them.",
			"inputSchema": obj(map[string]any{"status": map[string]any{"type": "string", "enum": []string{"pending", "claimed", "completed", "all"}}}),
		},
		{
			"name":        "handoff_get",
			"description": "Fetch one handoff by id (full body).",
			"inputSchema": obj(map[string]any{"id": str("Handoff id.")}, "id"),
		},
		{
			"name":        "handoff_thread",
			"description": "Show the whole back-and-forth of a thread, oldest first. Useful to recover context.",
			"inputSchema": obj(map[string]any{"thread": str("Thread id (t_...).")}, "thread"),
		},
		{
			"name":        "handoff_threads",
			"description": "List my threads with their status (open, done, needs_human), hop count, and who has to act next.",
			"inputSchema": obj(map[string]any{}),
		},
		{
			"name":        "handoff_search",
			"description": "Search past handoffs (title, body, refs) for a word or phrase, newest first. Use it to find an earlier decision or contract change before asking the peer again.",
			"inputSchema": obj(map[string]any{"query": str("Text to look for.")}, "query"),
		},
		{
			"name":        "handoff_peers",
			"description": "Show the other agents: whether each is listening for handoffs right now, when it was last seen, and how much work it has queued.",
			"inputSchema": obj(map[string]any{}),
		},
		{
			"name":        "handoff_complete",
			"description": "Mark a handoff I received as completed without sending a reply.",
			"inputSchema": obj(map[string]any{"id": str("Handoff id.")}, "id"),
		},
		{
			"name":        "handoff_autopilot",
			"description": "Turn autopilot on or off for this project. When on, every time I finish a turn the Stop hook waits for the next handoff and feeds it back to me, so the exchange continues without a human.",
			"inputSchema": obj(map[string]any{"enabled": map[string]any{"type": "boolean"}}, "enabled"),
		},
	}
}

func (s *Server) call(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	var a struct {
		To             string   `json:"to"`
		Kind           string   `json:"kind"`
		Title          string   `json:"title"`
		Body           string   `json:"body"`
		ReplyTo        string   `json:"reply_to"`
		Refs           []string `json:"refs"`
		TimeoutSeconds int      `json:"timeout_seconds"`
		Status         string   `json:"status"`
		ID             string   `json:"id"`
		Thread         string   `json:"thread"`
		Enabled        bool     `json:"enabled"`
		Query          string   `json:"query"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %w", err)
		}
	}
	if name == "handoff_autopilot" {
		if err := format.SetAutopilot(s.dir, a.Enabled); err != nil {
			return "", err
		}
		if a.Enabled {
			return "Autopilot ON for " + s.dir + ". When you finish a turn, the Stop hook will wait for the next handoff and hand it to you. Turn it off with handoff_autopilot enabled=false.", nil
		}
		return "Autopilot OFF for " + s.dir + ".", nil
	}
	c, peer, err := s.resolve()
	if err != nil {
		return "", err
	}

	switch name {
	case "handoff_send":
		to := a.To
		if to == "" {
			to = peer
		}
		if to == "" && a.ReplyTo != "" {
			if p, err := c.Get(ctx, a.ReplyTo); err == nil {
				to = p.From
				if p.Human { // answering an operator note: carry on with the peer, not the human
					to = otherAgent(ctx, c, p)
				}
			}
		}
		if to == "" {
			return "", fmt.Errorf("no recipient: pass `to` or set HANDOFF_PEER")
		}
		h, err := c.Send(ctx, store.Handoff{To: to, Kind: a.Kind, Title: a.Title, Body: a.Body, ReplyTo: a.ReplyTo, Refs: a.Refs})
		if err != nil {
			return "", err
		}
		msg := fmt.Sprintf("Sent %s to %s (thread %s, hop %d/%d, kind %s). %s", h.ID, h.To, h.Thread, h.Hop, h.MaxHops, h.Kind, presenceNote(ctx, c, h.To))
		if h.Kind == store.KindDone {
			return msg + " The thread is closed. Summarise the outcome for the human and stop.", nil
		}
		return msg + " End your turn now; if autopilot is on, the next handoff will be delivered to you automatically. Otherwise call handoff_wait.", nil

	case "handoff_wait":
		t := a.TimeoutSeconds
		if t <= 0 {
			t = 300
		}
		if t > 600 {
			t = 600
		}
		list, err := c.Inbox(ctx, "pending", time.Duration(t)*time.Second)
		if err != nil {
			return "", err
		}
		if len(list) == 0 {
			return fmt.Sprintf("No handoff arrived in %ds. Call handoff_wait again if you are still expecting one.", t), nil
		}
		return Receive(ctx, c, list[0], len(list)-1)

	case "handoff_inbox":
		list, err := c.Inbox(ctx, a.Status, 0)
		if err != nil {
			return "", err
		}
		if len(list) == 0 {
			return "Inbox empty.", nil
		}
		lines := make([]string, len(list))
		for i, h := range list {
			lines[i] = "- " + format.Summary(h)
		}
		return strings.Join(lines, "\n"), nil

	case "handoff_get":
		h, err := c.Get(ctx, a.ID)
		if err != nil {
			return "", err
		}
		return format.Handoff(h), nil

	case "handoff_thread":
		list, err := c.Thread(ctx, a.Thread)
		if err != nil {
			return "", err
		}
		return format.ThreadMarkdown(list), nil

	case "handoff_threads":
		list, err := c.Threads(ctx)
		if err != nil {
			return "", err
		}
		if len(list) == 0 {
			return "No threads yet.", nil
		}
		var b strings.Builder
		for _, t := range list {
			fmt.Fprintf(&b, "- %s [%s] %q, %s, hop %d/%d", t.ID, t.Status, t.Title, strings.Join(t.Participants, " <-> "), t.Hop, t.MaxHops)
			if t.BallWith != "" {
				fmt.Fprintf(&b, ", waiting on %s", t.BallWith)
			}
			b.WriteString("\n")
		}
		return b.String(), nil

	case "handoff_search":
		list, err := c.Search(ctx, a.Query)
		if err != nil {
			return "", err
		}
		if len(list) == 0 {
			return "No handoffs match.", nil
		}
		var b strings.Builder
		for _, h := range list {
			fmt.Fprintf(&b, "- %s (thread %s)\n", format.Summary(h), h.Thread)
		}
		b.WriteString("Use handoff_get or handoff_thread to read one in full.")
		return b.String(), nil

	case "handoff_peers":
		list, err := c.Agents(ctx)
		if err != nil {
			return "", err
		}
		me, _ := c.WhoAmI(ctx)
		var b strings.Builder
		for _, p := range list {
			if p.Name == me || p.Human {
				continue
			}
			fmt.Fprintf(&b, "- %s: %s, %d pending, %d in progress\n", p.Name, presence(p), p.Pending, p.Claimed)
		}
		return b.String(), nil

	case "handoff_complete":
		h, err := c.Complete(ctx, a.ID)
		if err != nil {
			return "", err
		}
		return "Completed " + format.Summary(h), nil
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

func presence(p store.AgentInfo) string {
	switch {
	case p.Waiting:
		return "listening now"
	case p.LastSeen == nil:
		return "never connected"
	default:
		return "not listening, last seen " + time.Since(*p.LastSeen).Round(time.Second).String() + " ago"
	}
}

// presenceNote says whether the recipient will pick the handoff up right away.
func presenceNote(ctx context.Context, c *client.Client, to string) string {
	list, err := c.Agents(ctx)
	if err != nil {
		return ""
	}
	for _, p := range list {
		if p.Name == to && !p.Human {
			if p.Waiting {
				return "The peer is listening and receives it now."
			}
			return "The peer is " + presence(p) + "; it will be delivered when their session next waits."
		}
	}
	return ""
}

// otherAgent picks the non-human participant of p's thread that isn't p's recipient.
func otherAgent(ctx context.Context, c *client.Client, p store.Handoff) string {
	list, err := c.Thread(ctx, p.Thread)
	if err != nil {
		return p.From
	}
	for i := len(list) - 1; i >= 0; i-- {
		for _, a := range []string{list[i].From, list[i].To} {
			if a != p.To && !list[i].Human && a != p.From {
				return a
			}
		}
	}
	return p.From
}

// Receive claims h and renders it. done/needs_human are completed straight away.
func Receive(ctx context.Context, c *client.Client, h store.Handoff, more int) (string, error) {
	var err error
	if h.Kind == store.KindDone || h.Kind == store.KindNeedsHuman {
		h, err = c.Complete(ctx, h.ID)
	} else {
		h, err = c.Claim(ctx, h.ID)
	}
	if err != nil {
		return "", err
	}
	out := format.Handoff(h)
	if more > 0 {
		out += fmt.Sprintf("\n\n_(%d more handoff(s) waiting after this one.)_", more)
	}
	return out, nil
}
