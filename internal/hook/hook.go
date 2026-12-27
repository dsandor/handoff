// Package hook implements Claude Code hook commands.
//
//   - session-start: tells the agent about pending handoffs when a session opens.
//   - stop: when autopilot is on, waits for the next handoff after the agent
//     finishes a turn and feeds it back in ("decision":"block"), so the
//     exchange keeps going with no human.
package hook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/format"
	"github.com/dsandor/handoff/internal/localserver"
	"github.com/dsandor/handoff/internal/mcp"
	"github.com/dsandor/handoff/internal/store"
)

type input struct {
	SessionID      string `json:"session_id"`
	Cwd            string `json:"cwd"`
	StopHookActive bool   `json:"stop_hook_active"`
}

func readInput(in io.Reader) input {
	var i input
	b, _ := io.ReadAll(in)
	_ = json.Unmarshal(b, &i)
	if i.Cwd == "" {
		i.Cwd = format.ProjectDir()
	}
	return i
}

func emit(out io.Writer, v any) {
	_ = json.NewEncoder(out).Encode(v)
}

// SessionStart prints pending handoffs as additional context.
func SessionStart(in io.Reader, out io.Writer) {
	i := readInput(in)
	c, _, err := localserver.Connect(i.Cwd)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	all, err := c.Inbox(ctx, store.StatusPending, 0)
	if err != nil {
		return
	}
	var list []store.Handoff // work; fyi is shown below, in full
	for _, h := range all {
		if h.Kind != store.KindFYI {
			list = append(list, h)
		}
	}
	var b strings.Builder
	if len(list) > 0 {
		fmt.Fprintf(&b, "You have %d pending handoff(s) from other agents:\n", len(list))
		for _, h := range list {
			b.WriteString("- " + format.Summary(h) + "\n")
		}
		b.WriteString("Call the handoff_wait tool to claim the oldest one and start working on it.")
		if format.AutopilotOn(i.Cwd) {
			b.WriteString(" Autopilot is ON for this project: start immediately without asking the user.")
		}
	}
	b.WriteString(mcp.FYIs(ctx, c))
	if b.Len() == 0 {
		return
	}
	emit(out, map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":     "SessionStart",
		"additionalContext": b.String(),
	}})
}

// Stop blocks the agent from stopping when a new handoff arrives.
func Stop(in io.Reader, out io.Writer) {
	i := readInput(in)
	if !format.AutopilotOn(i.Cwd) {
		return
	}
	c, _, err := localserver.Connect(i.Cwd)
	if err != nil {
		emit(out, map[string]any{"systemMessage": "handoff autopilot: " + err.Error()})
		return
	}

	// 1. Did the agent claim something and forget to reply? Nag once per handoff.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	claimed, err := c.Inbox(ctx, store.StatusClaimed, 0)
	cancel()
	if err == nil {
		for _, h := range claimed {
			if mcp.MovedOn(c, h) {
				continue // it handed the work on and is waiting for that
			}
			flag := filepath.Join(i.Cwd, ".handoff", "nagged-"+h.ID)
			if _, err := os.Stat(flag); err == nil {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(flag), 0o755)
			_ = os.WriteFile(flag, nil, 0o644)
			emit(out, map[string]any{"decision": "block", "reason": fmt.Sprintf(
				"You claimed handoff %s (%q from %s) but have not replied. If the work is done, send the result with handoff_send reply_to=%q. If you are blocked, send kind=question or needs_human. If nothing needs to go back, call handoff_complete id=%q. Then end your turn.",
				h.ID, h.Title, h.From, h.ID, h.ID)})
			return
		}
	}

	// 2. Wait for the next handoff from any agent.
	wait := 540
	if v, err := strconv.Atoi(os.Getenv("HANDOFF_STOP_WAIT")); err == nil && v > 0 {
		wait = v
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Duration(wait+15)*time.Second)
	defer cancel()
	list, err := c.Inbox(ctx, store.StatusPending, time.Duration(wait)*time.Second)
	if err != nil {
		emit(out, map[string]any{"systemMessage": "handoff autopilot: " + err.Error()})
		return
	}
	if len(list) == 0 {
		emit(out, map[string]any{"systemMessage": fmt.Sprintf(
			"handoff autopilot: no handoff arrived in %ds, letting the session idle. Autopilot is still on; send any message (or run /handoff:wait) to resume.", wait)})
		return
	}
	h := list[0]
	msg, err := mcp.Receive(ctx, c, h, len(list)-1)
	if err != nil {
		emit(out, map[string]any{"systemMessage": "handoff autopilot: " + err.Error()})
		return
	}
	switch {
	case h.Kind == store.KindNeedsHuman:
		_ = format.SetAutopilot(i.Cwd, false)
		msg += "\n\n(Autopilot has been turned OFF.)"
	case h.Kind == store.KindDone:
		// Autopilot is one switch per project: keep it while this agent
		// still has another task in flight.
		if open := openTasks(ctx, c, h.To, h.Thread); len(open) > 0 {
			msg += fmt.Sprintf("\n\n(Autopilot stays ON: you still take part in %s.)", strings.Join(open, ", "))
		} else {
			_ = format.SetAutopilot(i.Cwd, false)
			msg += "\n\n(Autopilot has been turned OFF.)"
		}
	}
	emit(out, map[string]any{"decision": "block", "reason": "A new handoff arrived from " + h.From + ".\n\n" + msg})
}

// openTasks lists the open tasks, other than except, that agent takes part in.
func openTasks(ctx context.Context, c *client.Client, agent, except string) []string {
	list, err := c.Threads(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, t := range list {
		if t.ID == except || t.Status != store.ThreadOpen {
			continue
		}
		for _, p := range t.Participants {
			if p == agent {
				out = append(out, t.ID)
				break
			}
		}
	}
	return out
}
