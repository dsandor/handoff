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
)

var validKinds = map[string]bool{
	KindRequest: true, KindResponse: true, KindQuestion: true, KindDone: true, KindNeedsHuman: true, KindNote: true,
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
	Human       bool       `json:"human,omitempty"` // sent by the human operator
	Hop         int        `json:"hop"`
	MaxHops     int        `json:"max_hops"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ClaimedAt   *time.Time `json:"claimed_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// ThreadSummary describes one conversation.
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
	observers map[string]bool // human operators: see everything, may post into any thread
}

// Open loads (or creates) a store. path == "" keeps everything in memory.
func Open(path string, maxHops int) (*Store, error) {
	if maxHops <= 0 {
		maxHops = 30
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
	}
	return s, nil
}

// SetObserver marks name as a human operator.
func (s *Store) SetObserver(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observers[name] = true
}

func (s *Store) canSee(h *Handoff, agent string) bool {
	return h.To == agent || h.From == agent || s.observers[agent]
}

// Create validates and stores a new handoff from h.From to h.To.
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

	var parent *Handoff
	if h.ReplyTo != "" {
		var ok bool
		parent, ok = s.items[h.ReplyTo]
		if !ok {
			return Handoff{}, fmt.Errorf("%w: reply_to %s", ErrNotFound, h.ReplyTo)
		}
		if !human && parent.To != h.From && parent.From != h.From {
			return Handoff{}, fmt.Errorf("%w: not a participant in %s", ErrForbidden, h.ReplyTo)
		}
		h.Thread = parent.Thread
		h.Hop = parent.Hop + 1
		if human {
			h.Hop = parent.Hop // operator notes don't use up the agents' hop budget
		}
		root, closed := s.threadRootLocked(h.Thread)
		if closed && !(human && h.Kind == KindDone) {
			return Handoff{}, fmt.Errorf("%w: thread %s is closed; start a new thread (no reply_to) for new work", ErrConflict, h.Thread)
		}
		// Acceptance: the side that asked for the work is the one that signs it off.
		if h.Kind == KindDone && !human && root != nil && root.From != h.From && !s.observers[root.From] {
			return Handoff{}, fmt.Errorf("%w: only %s (who opened thread %s) can send kind=done, after verifying the result on their side; send kind=response with your verification evidence instead",
				ErrForbidden, root.From, h.Thread)
		}
	} else {
		if h.Kind != KindRequest && h.Kind != KindNote {
			return Handoff{}, fmt.Errorf("%w: a new thread must start with kind=request; to answer a handoff pass reply_to", ErrInvalid)
		}
		h.Thread = "t_" + h.ID[2:]
		h.Hop = 0
	}

	if !human && h.Hop >= s.maxHops && h.Kind != KindDone && h.Kind != KindNeedsHuman {
		return Handoff{}, fmt.Errorf("%w: thread %s has %d hops (max %d); send kind=needs_human instead",
			ErrHopLimit, h.Thread, h.Hop, s.maxHops)
	}

	var before Handoff
	if parent != nil {
		before = *parent
		if parent.To == h.From && parent.Status != StatusCompleted {
			parent.Status = StatusCompleted
			parent.CompletedAt = &now
		}
	}
	cp := h
	s.items[h.ID] = &cp
	if err := s.saveLocked(); err != nil {
		delete(s.items, h.ID)
		if parent != nil {
			*parent = before
		}
		return Handoff{}, err
	}
	s.notifyLocked(h.To)
	return cp, nil
}

// threadRootLocked returns the first handoff of a thread and whether it is closed.
func (s *Store) threadRootLocked(thread string) (root *Handoff, closed bool) {
	for _, h := range s.items {
		if h.Thread != thread {
			continue
		}
		if root == nil || h.ID < root.ID {
			root = h
		}
		closed = closed || h.Kind == KindDone
	}
	return root, closed
}

// List returns handoffs addressed to agent with the given status, oldest first.
func (s *Store) List(agent, status string) []Handoff {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(agent, status)
}

func (s *Store) listLocked(agent, status string) []Handoff {
	out := []Handoff{}
	for _, h := range s.items {
		if h.To == agent && (status == "" || h.Status == status) {
			out = append(out, *h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Wait blocks until agent has at least one pending handoff or ctx ends.
func (s *Store) Wait(ctx context.Context, agent string) []Handoff {
	for {
		s.mu.Lock()
		if p := s.listLocked(agent, StatusPending); len(p) > 0 {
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

// Get returns one handoff if agent may see it.
func (s *Store) Get(id, agent string) (Handoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.items[id]
	if !ok {
		return Handoff{}, ErrNotFound
	}
	if !s.canSee(h, agent) {
		return Handoff{}, ErrForbidden
	}
	return *h, nil
}

// Thread returns every handoff in a thread, oldest first.
func (s *Store) Thread(thread, agent string) ([]Handoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Handoff{}
	member := s.observers[agent]
	for _, h := range s.items {
		if h.Thread == thread {
			out = append(out, *h)
			member = member || h.To == agent || h.From == agent
		}
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	if !member {
		return nil, ErrForbidden
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Threads lists the threads agent takes part in (all threads for an observer), newest first.
func (s *Store) Threads(agent string) []ThreadSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups := map[string][]*Handoff{}
	for _, h := range s.items {
		groups[h.Thread] = append(groups[h.Thread], h)
	}
	out := []ThreadSummary{}
	for id, list := range groups {
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		visible := s.observers[agent]
		parts := map[string]bool{}
		done := false
		for _, h := range list {
			visible = visible || h.To == agent || h.From == agent
			parts[h.From], parts[h.To] = true, true
			done = done || h.Kind == KindDone
		}
		if !visible {
			continue
		}
		first, last := list[0], list[len(list)-1]
		t := ThreadSummary{ID: id, Title: first.Title, OpenedBy: first.From, Status: ThreadOpen, Count: len(list),
			Hop: last.Hop, MaxHops: s.maxHops, LastKind: last.Kind, UpdatedAt: last.CreatedAt}
		switch {
		case done:
			t.Status = ThreadDone
		case last.Kind == KindNeedsHuman:
			t.Status = ThreadNeedsHuman
		default:
			t.BallWith = last.To
		}
		for p := range parts {
			if s.observers[p] {
				continue
			}
			t.Participants = append(t.Participants, p)
		}
		sort.Strings(t.Participants)
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}

// Search finds handoffs visible to agent whose title, body or refs contain q, newest first.
func (s *Store) Search(agent, q string, limit int) []Handoff {
	q = strings.ToLower(strings.TrimSpace(q))
	out := []Handoff{}
	if q == "" {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.items {
		if !s.canSee(h, agent) {
			continue
		}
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
		if h.To != agent {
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
