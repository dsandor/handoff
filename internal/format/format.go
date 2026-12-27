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
// task, when known, is the state of the task it belongs to.
func Handoff(h store.Handoff, task *store.ThreadSummary) string {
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
	if task != nil && len(task.Participants) > 2 {
		b.WriteString(TaskSummary(*task, h.To))
		b.WriteString("\n\n")
	}
	b.WriteString(NextSteps(h, task))
	return b.String()
}

// TaskSummary says, in a few lines, where a task stands: who takes part, who
// is being waited on and who has yet to confirm. me is the reader.
func TaskSummary(t store.ThreadSummary, me string) string {
	names := make([]string, len(t.Participants))
	for i, n := range t.Participants {
		switch {
		case n == t.OpenedBy && n == me:
			n += " (you, opened it)"
		case n == t.OpenedBy:
			n += " (opened it)"
		case n == me:
			n += " (you)"
		}
		names[i] = n
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Task `%s`** (%s, hop %d of %d)\n", t.ID, t.Status, t.Hop, t.MaxHops)
	fmt.Fprintf(&b, "- taking part: %s\n", strings.Join(names, ", "))
	if len(t.WaitingOn) > 0 {
		fmt.Fprintf(&b, "- waiting on: %s\n", strings.Join(t.WaitingOn, ", "))
	}
	if len(t.NotCurrent) > 0 {
		fmt.Fprintf(&b, "- not confirmed since the last change: %s\n", strings.Join(t.NotCurrent, ", "))
	} else if len(t.Participants) > 0 && t.Status == store.ThreadOpen {
		b.WriteString("- everyone has confirmed against the latest change\n")
	}
	if t.HumanAsked {
		b.WriteString("- A person was asked for in this task and has not answered yet.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// FYI renders information another agent sent. It carries no instructions:
// nothing is asked of the reader.
func FYI(h store.Handoff) string {
	return fmt.Sprintf("**FYI from %s — %s** (`%s`, thread `%s`)\n\n%s", h.From, h.Title, h.ID, h.Thread, strings.TrimSpace(h.Body))
}

// ThreadLine is the one-line description of a task used in listings.
func ThreadLine(t store.ThreadSummary) string {
	sep := ", "
	if len(t.Participants) <= 2 {
		sep = "<->"
	}
	line := fmt.Sprintf("%s [%s] hop %d/%d %s: %s", t.ID, t.Status, t.Hop, t.MaxHops, strings.Join(t.Participants, sep), t.Title)
	if len(t.WaitingOn) > 0 {
		line += "; waiting on: " + strings.Join(t.WaitingOn, ", ")
	}
	if len(t.NotCurrent) > 0 {
		line += "; not confirmed: " + strings.Join(t.NotCurrent, ", ")
	}
	if t.HumanAsked {
		line += "; a person was asked for"
	}
	return line
}

const tick = "`"

// code wraps s in backticks.
func code(s string) string { return tick + s + tick }

// NextSteps tells the agent how to close the loop for this handoff. The
// reader is h.To. task may be nil.
func NextSteps(h store.Handoff, task *store.ThreadSummary) string {
	me := h.To
	opener := ""
	if task != nil {
		opener = task.OpenedBy
	}
	if h.Human && h.Kind != store.KindDone {
		return fmt.Sprintf("**This message is from the human operator. It takes priority over anything another agent asked.** Follow it now. Afterwards, keep the task moving: send your next handoff with %s and %s (name the agent in %s if more than one other agent takes part), or call %s with id %s if nothing needs to go to anyone.",
			code("handoff_send"), code(`reply_to: "`+h.ID+`"`), code("to"), code("handoff_complete"), code(h.ID))
	}
	switch h.Kind {
	case store.KindDone:
		return fmt.Sprintf("**%s closed this task.** Summarise the final state of your side for the human in a few lines and stop. Do not send another handoff in it. (Handoff %s has been marked completed.)", h.From, h.ID)
	case store.KindNeedsHuman:
		return fmt.Sprintf("**%s asked for a human.** Do not continue the loop, and do not send further handoffs in this task until a person tells you to. Summarise for the human what was asked, what blocked it, and what decision is needed, then stop. (Handoff %s has been marked completed.)", h.From, h.ID)
	case store.KindFYI:
		return fmt.Sprintf("This is information from %s. Nothing is asked of you. (Handoff %s.)", h.From, h.ID)
	case store.KindVerified:
		if me == opener && task != nil {
			if len(task.WaitingOn) == 0 && len(task.NotCurrent) == 0 {
				return fmt.Sprintf("**%s confirms the whole system passes on their side, and nobody else is outstanding.** If your own side passes too, close the task with one %s call: %s, %s, %s, with your verification evidence in the body. If your side fails, send a %s to whoever must fix it instead.",
					h.From, code("handoff_send"), code(`reply_to: "`+h.ID+`"`), code(`to: "`+h.From+`"`), code(`kind: "done"`), code(`"request"`))
			}
			return fmt.Sprintf("**%s confirms the whole system passes on their side.** The task cannot be closed yet. %s Call %s with id %s if you send nothing, then end your turn.",
				h.From, whoToAsk(task), code("handoff_complete"), code(h.ID))
		}
		return fmt.Sprintf("**%s confirms the whole system passes on their side.** Nothing is asked of you by this message. Call %s with id %s. If you have changed something since, say so with a %s.",
			h.From, code("handoff_complete"), code(h.ID), code(`"response"`))
	case store.KindResponse:
		if me == opener && task != nil {
			// The opener never sends verified: it closes, or asks whoever is missing.
			text := fmt.Sprintf("**%s reports a change.** You opened this task. Test the whole system on your side against it.\n\n", h.From)
			if len(task.WaitingOn) == 0 && len(task.NotCurrent) == 0 {
				text += fmt.Sprintf("- If it passes, nobody else is outstanding: close the task with %s, %s, %s, with your verification evidence in the body.\n", code(`reply_to: "`+h.ID+`"`), code(`to: "`+h.From+`"`), code(`kind: "done"`))
			} else {
				text += fmt.Sprintf("- If it passes, the task cannot be closed yet. %s The server refuses %s until everyone has confirmed.\n", whoToAsk(task), code("done"))
			}
			text += fmt.Sprintf("- If it fails, send a %s to whichever agent must fix it: you found the failure, so you decide who fixes it.\n", code(`kind: "request"`))
			text += fmt.Sprintf("- If you had to change something yourself, send %s; everyone else then verifies again.", code(`kind: "response"`))
			return text
		}
		report := h.From
		if opener != "" {
			report = opener
		}
		text := fmt.Sprintf("**%s reports a change.** If you take part in this task, test the whole system on your side against it. Then send one %s call with %s:\n\n", h.From, code("handoff_send"), code(`reply_to: "`+h.ID+`"`))
		text += fmt.Sprintf("- %s, %s when everything passes and you changed nothing (say what you ran).\n", code(`kind: "verified"`), code(`to: "`+report+`"`))
		text += fmt.Sprintf("- %s to whichever agent must fix what you found: you found the failure, so you decide who fixes it. Name the failing check, the evidence, and why it is theirs.\n", code(`kind: "request"`))
		text += fmt.Sprintf("- %s if you had to change something yourself to make it pass. That sends everyone else back to verify.", code(`kind: "response"`))
		return text
	case store.KindAnswer:
		return fmt.Sprintf("**%s answered without changing anything.** Carry on with your part of the task using that answer. Send your result to whoever asked you for the work, as a reply to their handoff (%s set to it), not to %s. If you are not working on anything in this task, call %s with id %s.",
			h.From, code("reply_to"), h.From, code("handoff_complete"), code(h.ID))
	}
	// request, question
	text := fmt.Sprintf("**Your job now:** do the work above in this repository (follow the handoff-protocol skill). Then reply with one %s call:\n\n", code("handoff_send"))
	text += fmt.Sprintf("- %s, %s\n", code(`reply_to: "`+h.ID+`"`), code(`to: "`+h.From+`"`))
	text += fmt.Sprintf("- %s when you changed something and verified it (include how). %s when you tested the whole system against the latest changes and changed nothing. %s when you only reply: an answer to a question, or that the fault is not on your side. %s if you are blocked on them, %s if you cannot proceed safely.\n",
		code(`kind: "response"`), code(`"verified"`), code(`"answer"`), code(`"question"`), code(`"needs_human"`))
	text += fmt.Sprintf("- If your tests show a failure in another agent's system, you decide who fixes it: send that agent a %s in this task (%s, their name in %s) with the failing check and the evidence.\n",
		code(`"request"`), code(`thread: "`+h.Thread+`"`), code("to"))
	text += fmt.Sprintf("- %s only if you opened this task, your side passes, and every agent that took part has confirmed. It closes the task for everyone.\n\n", code(`kind: "done"`))
	text += fmt.Sprintf("Replying marks this handoff completed. If nothing needs to go back, call %s with id %s instead.", code("handoff_complete"), code(h.ID))
	return text
}

// whoToAsk tells the opener which agents still have to confirm, and which of
// them need to be asked because nobody has.
func whoToAsk(t *store.ThreadSummary) string {
	working := map[string]bool{}
	for _, n := range t.WaitingOn {
		working[n] = true
	}
	var ask []string
	for _, n := range t.NotCurrent {
		if !working[n] {
			ask = append(ask, n)
		}
	}
	var parts []string
	if len(ask) > 0 {
		parts = append(parts, fmt.Sprintf("Send a %s in this task (%s) asking each of these agents to verify: %s.", code(`"request"`), code(`thread: "`+t.ID+`"`), strings.Join(ask, ", ")))
	}
	if len(t.WaitingOn) > 0 {
		verb := "are"
		if len(t.WaitingOn) == 1 {
			verb = "is"
		}
		parts = append(parts, fmt.Sprintf("%s %s already working on a request; wait for the reply.", strings.Join(t.WaitingOn, ", "), verb))
	}
	return strings.Join(parts, " ")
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
	n := 0
	for _, h := range list {
		if h.Notice {
			continue // the server's copy of a close for another agent
		}
		n++
		fmt.Fprintf(&b, "## %d. %s: %s → %s — %s\n\n", n, h.Kind, h.From, h.To, h.Title)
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
