package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T, maxHops int) *Store {
	t.Helper()
	s, err := Open("", maxHops)
	if err != nil {
		t.Fatal(err)
	}
	s.SetObserver("human")
	return s
}

type opt func(*Handoff)

func inThread(id string) opt { return func(h *Handoff) { h.Thread = id } }
func replyTo(id string) opt  { return func(h *Handoff) { h.ReplyTo = id } }

func try(s *Store, from, to, kind string, opts ...opt) (Handoff, error) {
	h := Handoff{From: from, To: to, Kind: kind, Title: kind + " from " + from, Body: "body"}
	for _, o := range opts {
		o(&h)
	}
	return s.Create(h)
}

func send(t *testing.T, s *Store, from, to, kind string, opts ...opt) Handoff {
	t.Helper()
	h, err := try(s, from, to, kind, opts...)
	if err != nil {
		t.Fatalf("%s %s→%s: %v", kind, from, to, err)
	}
	return h
}

func TestThirdAgentJoinsByThread(t *testing.T) {
	s := newStore(t, 30)
	first := send(t, s, "matt", "ramesh", KindRequest)
	joined := send(t, s, "david", "matt", KindRequest, inThread(first.Thread))
	if joined.Thread != first.Thread {
		t.Fatalf("thread = %s, want %s", joined.Thread, first.Thread)
	}
}

func TestJoinUnknownOrClosedThread(t *testing.T) {
	s := newStore(t, 30)
	if _, err := try(s, "david", "matt", KindRequest, inThread("t_nope_000000")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown thread: %v", err)
	}
	req := send(t, s, "matt", "ramesh", KindRequest)
	resp := send(t, s, "ramesh", "matt", KindResponse, replyTo(req.ID))
	send(t, s, "matt", "ramesh", KindDone, replyTo(resp.ID))
	if _, err := try(s, "david", "matt", KindRequest, inThread(req.Thread)); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed thread: %v", err)
	}
}

func TestReplyByNonRecipientDoesNotComplete(t *testing.T) {
	s := newStore(t, 30)
	req := send(t, s, "matt", "ramesh", KindRequest)
	send(t, s, "david", "matt", KindAnswer, replyTo(req.ID)) // any agent may reply
	if got, _ := s.Get(req.ID, "matt"); got.Status != StatusPending {
		t.Fatalf("status after a bystander's reply = %s, want pending", got.Status)
	}
	send(t, s, "ramesh", "matt", KindResponse, replyTo(req.ID))
	if got, _ := s.Get(req.ID, "matt"); got.Status != StatusCompleted {
		t.Fatalf("status after the recipient's reply = %s, want completed", got.Status)
	}
}

func TestEveryoneReads(t *testing.T) {
	s := newStore(t, 30)
	req := send(t, s, "matt", "ramesh", KindRequest)
	if _, err := s.Get(req.ID, "david"); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if list, err := s.Thread(req.Thread, "david"); err != nil || len(list) != 1 {
		t.Fatalf("Thread: %v, %v", list, err)
	}
	if list := s.Threads("david"); len(list) != 1 {
		t.Fatalf("Threads: %v", list)
	}
	if list := s.Search("david", "body", 10); len(list) != 1 {
		t.Fatalf("Search: %v", list)
	}
	if list := s.List("david", ""); len(list) != 0 {
		t.Fatalf("david's inbox: %v", list)
	}
}

func TestHopsCountAcrossTheTask(t *testing.T) {
	s := newStore(t, 30)
	a := send(t, s, "matt", "ramesh", KindRequest)
	b := send(t, s, "ramesh", "matt", KindResponse, replyTo(a.ID))
	c := send(t, s, "david", "matt", KindRequest, inThread(a.Thread))
	d := send(t, s, "matt", "david", KindResponse, replyTo(c.ID))
	for i, h := range []Handoff{a, b, c, d} {
		if h.Hop != i {
			t.Fatalf("handoff %d has hop %d", i, h.Hop)
		}
	}
}

func TestHopLimitSpansTheTask(t *testing.T) {
	s := newStore(t, 3)
	a := send(t, s, "matt", "ramesh", KindRequest)
	send(t, s, "ramesh", "matt", KindResponse, replyTo(a.ID))
	send(t, s, "david", "matt", KindRequest, inThread(a.Thread))
	if _, err := try(s, "matt", "david", KindResponse, inThread(a.Thread)); !errors.Is(err, ErrHopLimit) {
		t.Fatalf("fourth handoff: %v, want the hop limit", err)
	}
	send(t, s, "matt", "david", KindNeedsHuman, inThread(a.Thread))
}

func TestFYIDoesNotCount(t *testing.T) {
	s := newStore(t, 30)
	a := send(t, s, "matt", "ramesh", KindRequest)
	fyi := send(t, s, "matt", "david", KindFYI, inThread(a.Thread))
	b := send(t, s, "ramesh", "matt", KindResponse, replyTo(a.ID))
	if fyi.Hop != 0 || b.Hop != 1 {
		t.Fatalf("fyi hop %d, next hop %d; want 0 (the hop it follows) and 1", fyi.Hop, b.Hop)
	}
	alone := send(t, s, "matt", "david", KindFYI)
	for _, th := range s.Threads("david") {
		if th.ID == alone.Thread && th.Status != ThreadInfo {
			t.Fatalf("fyi-only thread status = %s, want info", th.Status)
		}
	}
	if _, err := try(s, "matt", "david", KindVerified); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a thread starting with verified: %v", err)
	}
}

func TestSeqOrdersSameMillisecond(t *testing.T) {
	s := newStore(t, 1000)
	first := send(t, s, "matt", "ramesh", KindRequest)
	want := []string{first.ID}
	for i := 0; i < 50; i++ {
		want = append(want, send(t, s, "ramesh", "matt", KindAnswer, inThread(first.Thread)).ID)
	}
	list, _ := s.Thread(first.Thread, "matt")
	for i, h := range list {
		if h.ID != want[i] {
			t.Fatalf("position %d out of creation order", i)
		}
	}
}

func TestSeqContinuesAfterReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	s, _ := Open(path, 30)
	a, _ := try(s, "matt", "ramesh", KindRequest)
	try(s, "ramesh", "matt", KindResponse, replyTo(a.ID))
	s, err := Open(path, 30)
	if err != nil {
		t.Fatal(err)
	}
	c, err := try(s, "david", "matt", KindRequest, inThread(a.Thread))
	if err != nil || c.Seq != 3 {
		t.Fatalf("seq = %d, %v; want 3", c.Seq, err)
	}
}

func TestFYIDoesNotEndWait(t *testing.T) {
	s := newStore(t, 30)
	got := make(chan []Handoff, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { got <- s.Wait(ctx, "david") }()
	time.Sleep(50 * time.Millisecond)
	send(t, s, "matt", "david", KindFYI)
	select {
	case list := <-got:
		t.Fatalf("an fyi ended the wait: %v", list)
	case <-time.After(200 * time.Millisecond):
	}
	req := send(t, s, "matt", "david", KindRequest)
	select {
	case list := <-got:
		if len(list) != 1 || list[0].ID != req.ID {
			t.Fatalf("wait returned %v, want only the request", list)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the request did not end the wait")
	}
	if n := len(s.ListFYI("david", StatusPending)); n != 1 {
		t.Fatalf("pending fyi = %d", n)
	}
	if n := len(s.ListWork("david", StatusPending)); n != 1 {
		t.Fatalf("pending work = %d", n)
	}
}

func TestBroadcast(t *testing.T) {
	s := newStore(t, 30)
	list, err := s.Broadcast(Handoff{From: "matt", Kind: KindFYI, Title: "schema change", Body: "b"}, []string{"david", "ramesh", "zoe"})
	if err != nil || len(list) != 3 {
		t.Fatalf("Broadcast = %v, %v", list, err)
	}
	for _, h := range list {
		if h.Thread != list[0].Thread || h.Kind != KindFYI {
			t.Fatalf("broadcast handoff %+v", h)
		}
	}
	if _, err := s.Broadcast(Handoff{From: "matt", Kind: KindRequest, Title: "t", Body: "b"}, []string{"david"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("broadcast of a request: %v", err)
	}
	if _, err := s.Broadcast(Handoff{From: "matt", Kind: KindFYI, Title: "t", Body: "b"}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("broadcast to nobody: %v", err)
	}
}
