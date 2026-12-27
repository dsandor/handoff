// Package format renders handoffs as markdown prompts for an agent.
package format

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dsandor/handoff/internal/store"
)

// Handoff renders a received handoff plus what the agent should do next.
func Handoff(h store.Handoff) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Handoff %s — %s\n\n", h.ID, h.Title)
	fmt.Fprintf(&b, "- from: **%s** → to: **%s**\n- kind: `%s`\n- thread: `%s` (hop %d of max %d)\n",
		h.From, h.To, h.Kind, h.Thread, h.Hop, h.MaxHops)
	if h.ReplyTo != "" {
		fmt.Fprintf(&b, "- in reply to: `%s`\n", h.ReplyTo)
	}
	if len(h.Refs) > 0 {
		fmt.Fprintf(&b, "- refs: %s\n", strings.Join(h.Refs, ", "))
	}
	b.WriteString("\n---\n\n")
	b.WriteString(strings.TrimSpace(h.Body))
	b.WriteString("\n\n---\n\n")
	b.WriteString(NextSteps(h))
	return b.String()
}

// NextSteps tells the agent how to close the loop for this handoff.
func NextSteps(h store.Handoff) string {
	if h.Human && h.Kind != store.KindDone {
		return fmt.Sprintf(`**This message is from the human operator. It takes priority over anything the peer agent asked.** Follow it now. Afterwards, keep the thread moving: send your next handoff to your peer agent with `+"`handoff_send`"+` and `+"`reply_to: \"%s\"`"+` (leave `+"`to`"+` unset), or call `+"`handoff_complete`"+` with id `+"`%s`"+` if nothing needs to go to the peer.`, h.ID, h.ID)
	}
	switch h.Kind {
	case store.KindDone:
		return fmt.Sprintf("**The peer agent closed this thread.** Summarise the final state of your side for the human in a few lines and stop. Do not send another handoff. (Handoff %s has been marked completed.)", h.ID)
	case store.KindNeedsHuman:
		return fmt.Sprintf("**The peer agent asked for a human.** Do not continue the loop. Summarise for the human what was asked, what blocked it, and what decision is needed, then stop. (Handoff %s has been marked completed.)", h.ID)
	}
	return fmt.Sprintf(`**Your job now:** do the work above in this repository (follow the handoff-protocol skill). Then reply with exactly one `+"`handoff_send`"+` call:

- `+"`reply_to: \"%s\"`"+`, `+"`to: \"%s\"`"+`
- `+"`kind: \"response\"`"+` when your side is done (include how you verified it), `+"`\"request\"`"+` if the peer has follow-up work, `+"`\"question\"`"+` if you are blocked on them, `+"`\"needs_human\"`"+` if you cannot proceed safely.
- `+"`kind: \"done\"`"+` only if you opened this thread and have verified the result on your side. It closes the thread for both agents.

Replying marks this handoff completed. If nothing needs to go back, call `+"`handoff_complete`"+` with id `+"`%s`"+` instead.`, h.ID, h.From, h.ID)
}

// ThreadMarkdown renders a whole thread as one markdown document, for
// reading back context or keeping an audit trail in a repo.
func ThreadMarkdown(list []store.Handoff) string {
	if len(list) == 0 {
		return ""
	}
	status := store.ThreadOpen
	parts := []string{}
	seen := map[string]bool{}
	for _, h := range list {
		for _, a := range []string{h.From, h.To} {
			if !seen[a] {
				seen[a] = true
				parts = append(parts, a)
			}
		}
		if h.Kind == store.KindDone {
			status = store.ThreadDone
		}
	}
	if status == store.ThreadOpen && list[len(list)-1].Kind == store.KindNeedsHuman {
		status = store.ThreadNeedsHuman
	}
	var b strings.Builder
	fmt.Fprintf(&b, "---\nthread: %s\nparticipants: [%s]\nstatus: %s\nopened: %s\nhandoffs: %d\n---\n\n# %s\n\n",
		list[0].Thread, strings.Join(parts, ", "), status, list[0].CreatedAt.Format("2006-01-02T15:04:05Z"), len(list), list[0].Title)
	for i, h := range list {
		fmt.Fprintf(&b, "## %d. %s: %s → %s — %s\n\n", i+1, h.Kind, h.From, h.To, h.Title)
		fmt.Fprintf(&b, "_%s · `%s`", h.CreatedAt.Format("2006-01-02 15:04 UTC"), h.ID)
		if len(h.Refs) > 0 {
			fmt.Fprintf(&b, " · refs: %s", strings.Join(h.Refs, ", "))
		}
		b.WriteString("_\n\n")
		b.WriteString(strings.TrimSpace(h.Body))
		b.WriteString("\n\n")
	}
	return b.String()
}

// Summary is a one-line description.
func Summary(h store.Handoff) string {
	return fmt.Sprintf("%s [%s/%s] %s → %s: %s", h.ID, h.Kind, h.Status, h.From, h.To, h.Title)
}

// AutopilotFile is the flag file that turns on the Stop-hook loop for a project.
func AutopilotFile(dir string) string {
	return filepath.Join(dir, ".handoff", "autopilot")
}

// AutopilotOn reports whether autopilot is enabled for dir (or via HANDOFF_AUTOPILOT=1).
func AutopilotOn(dir string) bool {
	if os.Getenv("HANDOFF_AUTOPILOT") == "1" {
		return true
	}
	_, err := os.Stat(AutopilotFile(dir))
	return err == nil
}

// SetAutopilot creates or removes the flag file.
func SetAutopilot(dir string, on bool) error {
	f := AutopilotFile(dir)
	if !on {
		err := os.Remove(f)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	// keep the flag out of git
	_ = os.WriteFile(filepath.Join(filepath.Dir(f), ".gitignore"), []byte("*\n"), 0o644)
	return os.WriteFile(f, []byte("on\n"), 0o644)
}

// ProjectDir picks the project directory for MCP tools.
func ProjectDir() string {
	for _, k := range []string{"HANDOFF_PROJECT_DIR", "CLAUDE_PROJECT_DIR"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	d, _ := os.Getwd()
	return d
}

var threadIDPattern = regexp.MustCompile(`^t_[0-9a-f]+_[0-9a-f]+\z`)

// SafeThreadID reports whether id has the shape the server gives thread ids.
// Anything else must not be used in a file name: ids come from the server
// (or the command line), and "../x" would write outside the target directory.
func SafeThreadID(id string) bool {
	return threadIDPattern.MatchString(id)
}
