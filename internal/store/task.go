package store

import (
	"fmt"
	"sort"
	"strings"
)

// before reports whether a was created before b. The sequence number decides;
// handoffs stored before sequence numbers existed fall back to their ids,
// which sort by creation time, and come before any that have one.
func before(a, b *Handoff) bool {
	switch {
	case a.Seq > 0 && b.Seq > 0:
		return a.Seq < b.Seq
	case a.Seq == 0 && b.Seq == 0:
		return a.ID < b.ID
	}
	return a.Seq == 0
}

// counts reports whether h is part of the agents' work in a task. Operator
// messages, fyi and the server's close notices are not.
func counts(h *Handoff) bool {
	return !h.Human && !h.Notice && h.Kind != KindFYI && h.Kind != KindNote
}

// task is everything the rules need to know about one thread.
type task struct {
	id      string
	all     []*Handoff // every handoff, oldest first
	counted []*Handoff // those that count, oldest first
	closed  bool       // a done exists
	opener  string     // sender of the first counting handoff
	parts   map[string]bool
	change  *Handoff // the latest response: the last reported change
}

// taskLocked gathers a thread. It returns nil if the thread has no handoffs.
func (s *Store) taskLocked(thread string) *task {
	t := &task{id: thread, parts: map[string]bool{}}
	for _, h := range s.items {
		if h.Thread == thread {
			t.all = append(t.all, h)
		}
	}
	if len(t.all) == 0 {
		return nil
	}
	sort.Slice(t.all, func(i, j int) bool { return before(t.all[i], t.all[j]) })
	t.opener = t.all[0].From
	for _, h := range t.all {
		t.closed = t.closed || h.Kind == KindDone
		if !counts(h) {
			continue
		}
		if len(t.counted) == 0 {
			t.opener = h.From
		}
		t.counted = append(t.counted, h)
		switch h.Kind {
		case KindRequest, KindQuestion:
			t.parts[h.From], t.parts[h.To] = true, true
		case KindResponse, KindAnswer, KindVerified:
			t.parts[h.From] = true
		}
		if h.Kind == KindResponse {
			t.change = h
		}
	}
	for name := range t.parts {
		if s.observers[name] {
			delete(t.parts, name)
		}
	}
	return t
}

// current reports whether agent has confirmed against the latest change: it
// sent a response or a verified that is not older than that change.
func (t *task) current(agent string) bool {
	for i := len(t.counted) - 1; i >= 0; i-- {
		h := t.counted[i]
		if h.From != agent || (h.Kind != KindResponse && h.Kind != KindVerified) {
			continue
		}
		return t.change == nil || !before(h, t.change)
	}
	return false
}

// openWork lists requests and questions nobody has answered yet.
func (t *task) openWork() []*Handoff {
	var out []*Handoff
	for _, h := range t.counted {
		if (h.Kind == KindRequest || h.Kind == KindQuestion) && h.Status != StatusCompleted {
			out = append(out, h)
		}
	}
	return out
}

// notCurrent lists the agents taking part, other than the opener, that have
// not confirmed against the latest change.
func (t *task) notCurrent() []string {
	var out []string
	for name := range t.parts {
		if name != t.opener && !t.current(name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (t *task) status() string {
	switch {
	case t.closed:
		return ThreadDone
	case len(t.counted) == 0:
		return ThreadInfo
	case t.counted[len(t.counted)-1].Kind == KindNeedsHuman:
		return ThreadNeedsHuman
	}
	return ThreadOpen
}

// humanAsked reports whether an agent asked for a person and no person has
// posted since.
func (t *task) humanAsked() bool {
	asked := false
	for _, h := range t.all {
		switch {
		case h.Human:
			asked = false
		case h.Kind == KindNeedsHuman && !h.Notice:
			asked = true
		}
	}
	return asked
}

// closeBlockers explains why the opener may not close the task yet, or
// returns "". answering is the handoff the done replies to, which that reply
// completes.
func (t *task) closeBlockers(answering *Handoff, sender string) string {
	var why []string
	for _, h := range t.openWork() {
		if answering != nil && h.ID == answering.ID && h.To == sender {
			continue
		}
		why = append(why, fmt.Sprintf("waiting for %s to answer %s", h.To, h.ID))
	}
	if stale := t.notCurrent(); len(stale) > 0 {
		verb := "have"
		if len(stale) == 1 {
			verb = "has"
		}
		since := ""
		if t.change != nil {
			since = fmt.Sprintf(" since the last change (%s by %s)", t.change.ID, t.change.From)
		}
		why = append(why, fmt.Sprintf("%s %s not confirmed%s", strings.Join(stale, ", "), verb, since))
	}
	if len(why) == 0 {
		return ""
	}
	return fmt.Sprintf("cannot close task %s yet: %s. Ask them to verify the whole system and send kind=verified, then send done again. The human operator can close it from the dashboard.",
		t.id, strings.Join(why, "; "))
}

func (t *task) summary(maxHops int) ThreadSummary {
	first, last := t.all[0], t.all[len(t.all)-1]
	sum := ThreadSummary{ID: t.id, Title: first.Title, OpenedBy: t.opener, Status: t.status(), Count: len(t.all),
		MaxHops: maxHops, LastKind: last.Kind, UpdatedAt: last.CreatedAt, HumanAsked: t.humanAsked()}
	if n := len(t.counted); n > 0 {
		sum.Hop = n - 1
		sum.LastKind = t.counted[n-1].Kind
		if sum.Status == ThreadOpen {
			sum.BallWith = t.counted[n-1].To
		}
	}
	for name := range t.parts {
		sum.Participants = append(sum.Participants, name)
		if name == t.opener || t.current(name) {
			sum.Current = append(sum.Current, name)
		}
	}
	sort.Strings(sum.Participants)
	sort.Strings(sum.Current)
	if sum.Status == ThreadOpen || sum.Status == ThreadNeedsHuman {
		sum.NotCurrent = t.notCurrent()
		seen := map[string]bool{}
		for _, h := range t.openWork() {
			if !seen[h.To] {
				seen[h.To] = true
				sum.WaitingOn = append(sum.WaitingOn, h.To)
			}
		}
		sort.Strings(sum.WaitingOn)
	}
	return sum
}

// Summary describes one thread.
func (s *Store) Summary(thread string) (ThreadSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.taskLocked(thread)
	if t == nil {
		return ThreadSummary{}, ErrNotFound
	}
	return t.summary(s.maxHops), nil
}

// changeByOther returns the latest change made by anyone but agent, or nil.
func (t *task) changeByOther(agent string) *Handoff {
	for i := len(t.counted) - 1; i >= 0; i-- {
		if h := t.counted[i]; h.Kind == KindResponse && h.From != agent {
			return h
		}
	}
	return nil
}
