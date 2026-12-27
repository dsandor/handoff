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
	list, err := c.Inbox(ctx, store.StatusPending, 0)
	if err != nil || len(list) == 0 {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You have %d pending handoff(s) from your peer agent:\n", len(list))
	for _, h := range list {
		b.WriteString("- " + format.Summary(h) + "\n")
	}
	b.WriteString("Call the handoff_wait tool to claim the oldest one and start working on it.")
	if format.AutopilotOn(i.Cwd) {
		b.WriteString(" Autopilot is ON for this project: start immediately without asking the user.")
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

	// 2. Wait for the peer's next handoff.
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
	if h.Kind == store.KindDone || h.Kind == store.KindNeedsHuman {
		_ = format.SetAutopilot(i.Cwd, false)
		msg += "\n\n(Autopilot has been turned OFF.)"
	}
	emit(out, map[string]any{"decision": "block", "reason": "A new handoff arrived from your peer agent.\n\n" + msg})
}
