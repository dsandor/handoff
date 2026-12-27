// Package store holds handoffs, persists them to a JSON file, and lets
// agents long-poll for new work addressed to them.
package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kinds of handoff.
const (
	KindRequest    = "request"     // please do this work on your side
	KindResponse   = "response"    // I did what you asked; here is the result
	KindQuestion   = "question"    // I need an answer before I can continue
	KindDone       = "done"        // thread is complete; stop the loop
	KindNeedsHuman = "needs_human" // agents are stuck; stop and get a human
	KindNote       = "note"        // instruction from the human operator
	KindVerified   = "verified"    // I tested the whole system against the latest changes; I changed nothing
	KindAnswer     = "answer"      // a reply that changed and tested nothing (answering a question, "not my side")
	KindFYI        = "fyi"         // information for another agent; nothing is asked
)

// Statuses of a handoff.
const (
	StatusPending   = "pending"
	StatusClaimed   = "claimed"
	StatusCompleted = "completed"
)

// Statuses of a thread.
const (
	ThreadOpen       = "open"
	ThreadDone       = "done"
	ThreadNeedsHuman = "needs_human"
	ThreadInfo       = "info" // holds only fyi and operator notes: nothing to do, nothing to close
)

// AllAgents as a recipient sends an fyi to every other agent. It is not a
// valid agent name.
const AllAgents = "all"

var validKinds = map[string]bool{
	KindRequest: true, KindResponse: true, KindQuestion: true, KindDone: true, KindNeedsHuman: true, KindNote: true,
	KindVerified: true, KindAnswer: true, KindFYI: true,
}

// Errors returned by the store.
var (
	ErrNotFound  = errors.New("not found")
	ErrForbidden = errors.New("forbidden")
	ErrInvalid   = errors.New("invalid")
	ErrConflict  = errors.New("conflict")
	ErrHopLimit  = errors.New("hop limit reached")
)

// Handoff is one unit of work passed from one agent to another.
type Handoff struct {
	ID          string     `json:"id"`
	Thread      string     `json:"thread"`
	ReplyTo     string     `json:"reply_to,omitempty"`
	From        string     `json:"from"`
	To          string     `json:"to"`
	Kind        string     `json:"kind"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	Refs        []string   `json:"refs,omitempty"`
	Human       bool       `json:"human,omitempty"`  // sent by the human operator
	Notice      bool       `json:"notice,omitempty"` // the server's copy of a done/needs_human for another agent in the task
	Seq         int64      `json:"seq,omitempty"`    // order of creation across the store
	Hop         int        `json:"hop"`
	MaxHops     int        `json:"max_hops"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ClaimedAt   *time.Time `json:"claimed_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// ThreadSummary describes one task: a thread that any number of agents can
// take part in.
type ThreadSummary struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	OpenedBy     string    `json:"opened_by"`
	Participants []string  `json:"participants"`
	Status       string    `json:"status"`
	BallWith     string    `json:"ball_with,omitempty"` // who has to act next (open threads)
	Count        int       `json:"count"`
	Hop          int       `json:"hop"`
	MaxHops      int       `json:"max_hops"`
	LastKind     string    `json:"last_kind"`
	UpdatedAt    time.Time `json:"updated_at"`
	WaitingOn    []string  `json:"waiting_on,omitempty"`  // agents with a request or question they have not answered
	Current      []string  `json:"current,omitempty"`     // taking part and confirmed against the latest change
	NotCurrent   []string  `json:"not_current,omitempty"` // taking part, not the opener, not confirmed
	HumanAsked   bool      `json:"human_asked,omitempty"` // an agent asked for a person and none has posted since
}

// AgentInfo is an agent plus its presence, as reported by the server.
type AgentInfo struct {
	Name     string     `json:"name"`
	Human    bool       `json:"human,omitempty"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
	Waiting  bool       `json:"waiting"` // currently long-polling for work
	Pending  int        `json:"pending"`
	Claimed  int        `json:"claimed"`
}

// Store is a concurrency-safe handoff store.
type Store struct {
	mu        sync.Mutex
	path      string
	maxHops   int
	items     map[string]*Handoff
	waiters   map[string]chan struct{}
	observers map[string]bool // human operators: may post notes and close any thread
	seq       int64           // highest sequence number handed out
}

// Open loads (or creates) a store. path == "" keeps everything in memory.
func Open(path string, maxHops int) (*Store, error) {
	if maxHops <= 0 {
		maxHops = 60
	}
	s := &Store{path: path, maxHops: maxHops, items: map[string]*Handoff{},
		waiters: map[string]chan struct{}{}, observers: map[string]bool{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var list []*Handoff
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	for _, h := range list {
		s.items[h.ID] = h
		if h.Seq > s.seq {
			s.seq = h.Seq
		}
	}
	return s, nil
}

// SetObserver marks name as a human operator.
func (s *Store) SetObserver(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observers[name] = true
}

// Create validates and stores a new handoff from h.From to h.To.
//
// A handoff joins an existing thread through ReplyTo (the handoff it answers)
// or Thread (the task it belongs to). Any agent may post into any open
// thread. With neither, it starts a new thread.
func (s *Store) Create(h Handoff) (Handoff, error) {
	if h.To == "" || h.Title == "" || h.Body == "" {
		return Handoff{}, fmt.Errorf("%w: to, title and body are required", ErrInvalid)
	}
	if h.Kind == "" {
		h.Kind = KindRequest
	}
	if !validKinds[h.Kind] {
		return Handoff{}, fmt.Errorf("%w: unknown kind %q", ErrInvalid, h.Kind)
	}
	if h.To == h.From {
		return Handoff{}, fmt.Errorf("%w: cannot hand off to yourself", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	human := s.observers[h.From]
	if h.Kind == KindNote && !human {
		return Handoff{}, fmt.Errorf("%w: only the human operator can send kind=note", ErrInvalid)
	}
	now := time.Now().UTC()
	h.ID = newID()
	h.Status = StatusPending
	h.CreatedAt = now
	h.ClaimedAt, h.CompletedAt = nil, nil
	h.MaxHops = s.maxHops
	h.Human = human
	h.Notice = false

	var parent *Handoff
	if h.ReplyTo != "" {
		var ok bool
		if parent, ok = s.items[h.ReplyTo]; !ok {
			return Handoff{}, fmt.Errorf("%w: reply_to %s", ErrNotFound, h.ReplyTo)
		}
		h.Thread = parent.Thread
	}
	var t *task
	if h.Thread != "" {
		if t = s.taskLocked(h.Thread); t == nil {
			return Handoff{}, fmt.Errorf("%w: thread %s", ErrNotFound, h.Thread)
		}
		if t.closed && !(human && h.Kind == KindDone) {
			return Handoff{}, fmt.Errorf("%w: thread %s is closed; start a new thread (no reply_to) for new work", ErrConflict, h.Thread)
		}
		if h.Kind == KindDone && !human {
			if len(t.counted) == 0 {
				return Handoff{}, fmt.Errorf("%w: thread %s only holds information; there is nothing to close", ErrInvalid, h.Thread)
			}
			// Acceptance: the side that asked for the work is the one that signs it off.
			if t.opener != h.From && !s.observers[t.opener] {
				return Handoff{}, fmt.Errorf("%w: only %s (who opened thread %s) can send kind=done, after verifying the result on their side; send kind=response with your verification evidence instead",
					ErrForbidden, t.opener, h.Thread)
			}
			// ...and only once everyone who took part has confirmed.
			if why := t.closeBlockers(parent, h.From); why != "" {
				return Handoff{}, fmt.Errorf("%w: %s", ErrConflict, why)
			}
		}
		// A verified has to answer the latest change, or it would confirm
		// something its sender never tested.
		if h.Kind == KindVerified && !human {
			if c := t.changeByOther(h.From); c != nil && (parent == nil || before(parent, c)) {
				return Handoff{}, fmt.Errorf("%w: %s changed something (%s) after what you are answering. Test the whole system against that change, then send kind=verified again with reply_to=%s",
					ErrConflict, c.From, c.ID, c.ID)
			}
		}
		h.Hop = len(t.counted)
		if !counts(&h) && h.Hop > 0 {
			h.Hop-- // notes and fyi sit at the hop of the work they follow
		}
	} else {
		if h.Kind != KindRequest && h.Kind != KindNote && h.Kind != KindFYI {
			return Handoff{}, fmt.Errorf("%w: a new thread must start with kind=request; to answer a handoff pass reply_to", ErrInvalid)
		}
		h.Thread = "t_" + h.ID[2:]
		h.Hop = 0
	}
	// The hop budget is shared by every agent in the task.
	if counts(&h) && h.Hop >= s.maxHops && h.Kind != KindDone && h.Kind != KindNeedsHuman {
		return Handoff{}, fmt.Errorf("%w: thread %s has %d hops (max %d); send kind=needs_human instead",
			ErrHopLimit, h.Thread, h.Hop, s.maxHops)
	}

	// Settle what this handoff answers. Each change is remembered so a failed
	// save can undo it.
	type saved struct {
		at  *Handoff
		was Handoff
	}
	var undo []saved
	settle := func(x *Handoff) {
		if x.Status != StatusCompleted {
			undo = append(undo, saved{x, *x})
			x.Status = StatusCompleted
			x.CompletedAt = &now
		}
	}
	if parent != nil && parent.To == h.From {
		settle(parent)
	}
	if t != nil && counts(&h) {
		for _, x := range t.all {
			if x.To != h.From || x.Status != StatusClaimed {
				continue // only what the sender has read
			}
			switch x.Kind {
			case KindResponse, KindVerified, KindAnswer:
				settle(x) // a report needs no reply of its own
			case KindRequest, KindQuestion:
				if h.Kind == KindVerified || h.Kind == KindResponse {
					settle(x) // "it passes" or "I changed it" answers every ask it had read
				}
			}
		}
	}
	// A close settles everything still open in the task, so nobody is handed
	// work in a task that is already closed.
	if h.Kind == KindDone && t != nil {
		for _, x := range t.all {
			settle(x)
		}
	}
	seqBefore := s.seq
	s.seq++
	h.Seq = s.seq
	cp := h
	added := []*Handoff{&cp}
	// A close or a call for a person concerns every agent in the task, not
	// only the one it is addressed to: each of the others gets a copy.
	if (h.Kind == KindDone || h.Kind == KindNeedsHuman) && t != nil {
		for name := range t.parts {
			if name == h.From || name == h.To {
				continue
			}
			n := h
			n.ID, n.To, n.ReplyTo, n.Notice = newID(), name, "", true
			s.seq++
			n.Seq = s.seq
			added = append(added, &n)
		}
	}
	for _, a := range added {
		s.items[a.ID] = a
	}
	if err := s.saveLocked(); err != nil {
		for _, a := range added {
			delete(s.items, a.ID)
		}
		s.seq = seqBefore
		for _, u := range undo {
			*u.at = u.was
		}
		return Handoff{}, err
	}
	for _, a := range added {
		s.notifyLocked(a.To)
	}
	return cp, nil
}

// Broadcast sends one fyi to each recipient, all in one thread.
func (s *Store) Broadcast(h Handoff, to []string) ([]Handoff, error) {
	if h.Kind != KindFYI {
		return nil, fmt.Errorf("%w: only kind=fyi can be sent to all", ErrInvalid)
	}
	if len(to) == 0 {
		return nil, fmt.Errorf("%w: nobody else is on this server to tell", ErrInvalid)
	}
	var out []Handoff
	for _, name := range to {
		h.To = name
		got, err := s.Create(h)
		if err != nil {
			return out, err
		}
		if h.Thread == "" && h.ReplyTo == "" {
			h.Thread = got.Thread // the rest join the thread the first one started
		}
		out = append(out, got)
	}
	return out, nil
}

// List returns handoffs addressed to agent with the given status, oldest first.
func (s *Store) List(agent, status string) []Handoff {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(agent, status, func(*Handoff) bool { return true })
}

// ListWork is List without fyi: what the agent is expected to act on.
func (s *Store) ListWork(agent, status string) []Handoff {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(agent, status, isWork)
}

// ListFYI returns only the fyi addressed to agent.
func (s *Store) ListFYI(agent, status string) []Handoff {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(agent, status, func(h *Handoff) bool { return !isWork(h) })
}

func isWork(h *Handoff) bool { return h.Kind != KindFYI }

func urgent(h *Handoff) bool { return h.Kind == KindDone || h.Kind == KindNeedsHuman }

func (s *Store) listLocked(agent, status string, keep func(*Handoff) bool) []Handoff {
	list := []*Handoff{}
	for _, h := range s.items {
		if h.To == agent && (status == "" || h.Status == status) && keep(h) {
			list = append(list, h)
		}
	}
	// A close or a call for a person comes before older work.
	sort.Slice(list, func(i, j int) bool {
		if ui, uj := urgent(list[i]), urgent(list[j]); ui != uj {
			return ui
		}
		return before(list[i], list[j])
	})
	out := make([]Handoff, len(list))
	for i, h := range list {
		out[i] = *h
	}
	return out
}

// Wait blocks until agent has pending work or ctx ends. An fyi alone does
// not end the wait: it asks nothing of the agent.
func (s *Store) Wait(ctx context.Context, agent string) []Handoff {
	for {
		s.mu.Lock()
		if p := s.listLocked(agent, StatusPending, isWork); len(p) > 0 {
			s.mu.Unlock()
			return p
		}
		ch, ok := s.waiters[agent]
		if !ok {
			ch = make(chan struct{})
			s.waiters[agent] = ch
		}
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return []Handoff{}
		}
	}
}

// Claim marks a pending handoff as being worked on by its recipient.
func (s *Store) Claim(id, agent string) (Handoff, error) {
	return s.transition(id, agent, func(h *Handoff, now time.Time) error {
		switch h.Status {
		case StatusClaimed:
			return nil // idempotent
		case StatusCompleted:
			return fmt.Errorf("%w: %s already completed", ErrConflict, id)
		}
		h.Status = StatusClaimed
		h.ClaimedAt = &now
		return nil
	})
}

// Complete marks a handoff finished without sending a reply.
func (s *Store) Complete(id, agent string) (Handoff, error) {
	return s.transition(id, agent, func(h *Handoff, now time.Time) error {
		if h.Status != StatusCompleted {
			h.Status = StatusCompleted
			h.CompletedAt = &now
		}
		return nil
	})
}

func (s *Store) transition(id, agent string, fn func(*Handoff, time.Time) error) (Handoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.items[id]
	if !ok {
		return Handoff{}, ErrNotFound
	}
	if h.To != agent {
		return Handoff{}, fmt.Errorf("%w: only the recipient can change %s", ErrForbidden, id)
	}
	before := *h
	if err := fn(h, time.Now().UTC()); err != nil {
		return Handoff{}, err
	}
	if err := s.saveLocked(); err != nil {
		*h = before
		return Handoff{}, err
	}
	return *h, nil
}

// Get returns one handoff. Every agent on the server may read every task.
func (s *Store) Get(id, _ string) (Handoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.items[id]
	if !ok {
		return Handoff{}, ErrNotFound
	}
	return *h, nil
}

// Thread returns every handoff in a thread, oldest first.
func (s *Store) Thread(thread, _ string) ([]Handoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.taskLocked(thread)
	if t == nil {
		return nil, ErrNotFound
	}
	out := make([]Handoff, len(t.all))
	for i, h := range t.all {
		out[i] = *h
	}
	return out, nil
}

// Threads lists every thread, newest first.
func (s *Store) Threads(_ string) []ThreadSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := map[string]bool{}
	for _, h := range s.items {
		ids[h.Thread] = true
	}
	out := []ThreadSummary{}
	for id := range ids {
		out = append(out, s.taskLocked(id).summary(s.maxHops))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}

// Search finds handoffs whose title, body or refs contain q, newest first.
func (s *Store) Search(_, q string, limit int) []Handoff {
	q = strings.ToLower(strings.TrimSpace(q))
	out := []Handoff{}
	if q == "" {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.items {
		hay := strings.ToLower(h.Title + "\n" + h.Body + "\n" + strings.Join(h.Refs, "\n"))
		if strings.Contains(hay, q) {
			out = append(out, *h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Counts returns how many handoffs addressed to agent are pending and claimed.
func (s *Store) Counts(agent string) (pending, claimed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.items {
		if h.To != agent || !isWork(h) {
			continue
		}
		switch h.Status {
		case StatusPending:
			pending++
		case StatusClaimed:
			claimed++
		}
	}
	return
}

// RequeueStale moves claims older than ttl back to pending (crash recovery).
func (s *Store) RequeueStale(ttl time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	cutoff := time.Now().Add(-ttl)
	for _, h := range s.items {
		if h.Status == StatusClaimed && h.ClaimedAt != nil && h.ClaimedAt.Before(cutoff) {
			h.Status = StatusPending
			h.ClaimedAt = nil
			s.notifyLocked(h.To)
			n++
		}
	}
	if n > 0 {
		_ = s.saveLocked()
	}
	return n
}

func (s *Store) notifyLocked(agent string) {
	if ch, ok := s.waiters[agent]; ok {
		close(ch)
		delete(s.waiters, agent)
	}
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	list := make([]*Handoff, 0, len(s.items))
	for _, h := range s.items {
		list = append(list, h)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// newID returns a time-sortable id like h_0193f2a1b2c3_9f3a1c.
func newID() string {
	var r [3]byte
	_, _ = rand.Read(r[:])
	return fmt.Sprintf("h_%012x_%s", time.Now().UnixMilli(), hex.EncodeToString(r[:]))
}
