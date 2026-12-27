package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func summary(t *testing.T, s *Store, thread string) ThreadSummary {
	t.Helper()
	sum, err := s.Summary(thread)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

// threeWay: matt opens with ramesh, david joins and matt changes something
// for him. Returns the thread; ramesh is stale, david has an answered request.
func threeWay(t *testing.T, s *Store) (thread string, toRamesh, fromDavid Handoff) {
	t.Helper()
	toRamesh = send(t, s, "matt", "ramesh", KindRequest)
	send(t, s, "ramesh", "matt", KindResponse, replyTo(toRamesh.ID))
	fromDavid = send(t, s, "david", "matt", KindRequest, inThread(toRamesh.Thread))
	send(t, s, "matt", "david", KindResponse, replyTo(fromDavid.ID))
	return toRamesh.Thread, toRamesh, fromDavid
}

func TestTwoAgentCloseUnchanged(t *testing.T) {
	s := newStore(t, 30)
	req := send(t, s, "api", "web", KindRequest)
	resp := send(t, s, "web", "api", KindResponse, replyTo(req.ID))
	send(t, s, "api", "web", KindDone, replyTo(resp.ID))
	if st := summary(t, s, req.Thread).Status; st != ThreadDone {
		t.Fatalf("status = %s", st)
	}
}

func TestCloseBlockedByOpenRequest(t *testing.T) {
	s := newStore(t, 30)
	a := send(t, s, "matt", "ramesh", KindRequest)
	b := send(t, s, "matt", "david", KindRequest, inThread(a.Thread))
	send(t, s, "ramesh", "matt", KindResponse, replyTo(a.ID))
	_, err := try(s, "matt", "ramesh", KindDone, inThread(a.Thread))
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "waiting for david to answer "+b.ID) {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseBlockedUntilVerified(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	_, err := try(s, "matt", "ramesh", KindDone, inThread(thread))
	// matt's change for david is the latest: ramesh confirmed before it, and
	// david asked for it but has not confirmed it yet.
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "david, ramesh have not confirmed since the last change") {
		t.Fatalf("err = %v", err)
	}
	send(t, s, "ramesh", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	_, err = try(s, "matt", "ramesh", KindDone, inThread(thread))
	if err == nil || !strings.Contains(err.Error(), "david has not confirmed") {
		t.Fatalf("after ramesh verified, only david is left: err = %v", err)
	}
	send(t, s, "david", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	send(t, s, "matt", "ramesh", KindDone, inThread(thread))
}

func TestLaterResponseMakesOthersStale(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "ramesh", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	send(t, s, "david", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	if nc := summary(t, s, thread).NotCurrent; len(nc) != 0 {
		t.Fatalf("not current = %v, want none", nc)
	}
	send(t, s, "ramesh", "david", KindResponse, inThread(thread)) // ramesh changes something
	sum := summary(t, s, thread)
	if !reflect.DeepEqual(sum.NotCurrent, []string{"david"}) {
		t.Fatalf("not current = %v, want [david] (matt opened, ramesh made the change)", sum.NotCurrent)
	}
	if !reflect.DeepEqual(sum.Current, []string{"matt", "ramesh"}) {
		t.Fatalf("current = %v", sum.Current)
	}
	send(t, s, "david", "ramesh", KindVerified, replyTo(lastChange(t, s, thread)))
	if nc := summary(t, s, thread).NotCurrent; len(nc) != 0 {
		t.Fatalf("not current = %v, want none", nc)
	}
}

func TestReverifyRequestDoesNotMakeStale(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "ramesh", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	again := send(t, s, "matt", "david", KindRequest, inThread(thread))
	send(t, s, "david", "matt", KindVerified, replyTo(again.ID))
	if nc := summary(t, s, thread).NotCurrent; len(nc) != 0 {
		t.Fatalf("not current = %v; a request to re-verify is not a change", nc)
	}
}

func TestAnswerIsNeutral(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "ramesh", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	send(t, s, "david", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	send(t, s, "ramesh", "matt", KindAnswer, inThread(thread))
	if nc := summary(t, s, thread).NotCurrent; len(nc) != 0 {
		t.Fatalf("an answer made someone stale: %v", nc)
	}
	send(t, s, "zoe", "matt", KindAnswer, inThread(thread))
	sum := summary(t, s, thread)
	if !reflect.DeepEqual(sum.NotCurrent, []string{"zoe"}) || !contains(sum.Participants, "zoe") {
		t.Fatalf("zoe only answered: participants %v, not current %v", sum.Participants, sum.NotCurrent)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestOnlyOpenerClosesStill(t *testing.T) {
	s := newStore(t, 30)
	req := send(t, s, "matt", "ramesh", KindRequest)
	_, err := try(s, "ramesh", "matt", KindDone, replyTo(req.ID))
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "only matt") {
		t.Fatalf("err = %v", err)
	}
}

func TestHumanClosesRegardless(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "matt", "david", KindRequest, inThread(thread)) // open work, and ramesh is stale
	send(t, s, "human", "matt", KindDone, inThread(thread))
	if st := summary(t, s, thread).Status; st != ThreadDone {
		t.Fatalf("status = %s", st)
	}
	// one close from the human reaches every agent in the task
	for _, name := range []string{"matt", "ramesh", "david"} {
		n := 0
		for _, h := range s.List(name, StatusPending) {
			if h.Kind == KindDone && h.Human {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%s got %d close messages from the human, want 1", name, n)
		}
	}
}

func TestRefusalMentionsHuman(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	_, err := try(s, "matt", "ramesh", KindDone, inThread(thread))
	if err == nil || !strings.Contains(err.Error(), "The human operator can close it") {
		t.Fatalf("err = %v", err)
	}
}

func TestFYIRecipientDoesNotTakePart(t *testing.T) {
	s := newStore(t, 30)
	req := send(t, s, "matt", "ramesh", KindRequest)
	send(t, s, "matt", "david", KindFYI, inThread(req.Thread))
	resp := send(t, s, "ramesh", "matt", KindResponse, replyTo(req.ID))
	if p := summary(t, s, req.Thread).Participants; !reflect.DeepEqual(p, []string{"matt", "ramesh"}) {
		t.Fatalf("participants = %v", p)
	}
	send(t, s, "matt", "ramesh", KindDone, replyTo(resp.ID))
	if n := len(s.ListWork("david", "")); n != 0 {
		t.Fatalf("david got %d work items from a task he only heard about", n)
	}
}

func TestDoneNotifiesOthers(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "ramesh", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	send(t, s, "david", "matt", KindVerified, replyTo(lastChange(t, s, thread)))
	for _, h := range s.List("david", StatusPending) {
		s.Complete(h.ID, "david")
	}
	got := make(chan []Handoff, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { got <- s.Wait(ctx, "david") }()
	time.Sleep(50 * time.Millisecond)
	before := summary(t, s, thread)
	send(t, s, "matt", "ramesh", KindDone, inThread(thread))

	list := <-got
	if len(list) != 1 || list[0].Kind != KindDone || !list[0].Notice || list[0].From != "matt" {
		t.Fatalf("david's wait returned %+v", list)
	}
	dones := 0
	for _, h := range s.List("ramesh", "") {
		if h.Kind == KindDone {
			dones++
			if h.Notice {
				t.Fatal("the addressed agent got a notice instead of the original")
			}
		}
	}
	if dones != 1 {
		t.Fatalf("ramesh has %d done handoffs, want 1", dones)
	}
	after := summary(t, s, thread)
	if after.Hop != before.Hop+1 || !reflect.DeepEqual(after.Participants, before.Participants) {
		t.Fatalf("notices changed hop or participants: %+v -> %+v", before, after)
	}
}

func TestNeedsHumanNotifiesOthers(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "david", "matt", KindNeedsHuman, inThread(thread))
	found := false
	for _, h := range s.List("ramesh", StatusPending) {
		found = found || (h.Kind == KindNeedsHuman && h.Notice && h.From == "david")
	}
	if !found {
		t.Fatal("ramesh was not told a person was asked for")
	}
}

func TestHumanAskedIsSticky(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "david", "matt", KindNeedsHuman, inThread(thread))
	if sum := summary(t, s, thread); sum.Status != ThreadNeedsHuman || !sum.HumanAsked {
		t.Fatalf("summary = %+v", sum)
	}
	send(t, s, "ramesh", "matt", KindResponse, inThread(thread)) // was mid-work
	if sum := summary(t, s, thread); sum.Status != ThreadOpen || !sum.HumanAsked {
		t.Fatalf("after a later post: status %s, human asked %v; want open and still asked", sum.Status, sum.HumanAsked)
	}
	send(t, s, "human", "matt", KindNote, inThread(thread))
	if summary(t, s, thread).HumanAsked {
		t.Fatal("still marked after the human posted")
	}
}

func TestInfoThreadBecomesTask(t *testing.T) {
	s := newStore(t, 30)
	fyi := send(t, s, "matt", "ramesh", KindFYI)
	if _, err := try(s, "matt", "ramesh", KindDone, inThread(fyi.Thread)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("done in an info thread: %v", err)
	}
	req := send(t, s, "ramesh", "matt", KindRequest, inThread(fyi.Thread))
	sum := summary(t, s, fyi.Thread)
	if sum.OpenedBy != "ramesh" || sum.Status != ThreadOpen {
		t.Fatalf("summary = %+v", sum)
	}
	resp := send(t, s, "matt", "ramesh", KindResponse, replyTo(req.ID))
	if _, err := try(s, "matt", "ramesh", KindDone, inThread(fyi.Thread)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("matt sent the fyi but ramesh opened the work: %v", err)
	}
	send(t, s, "ramesh", "matt", KindDone, replyTo(resp.ID))
}

func TestSummaryWaitingOn(t *testing.T) {
	s := newStore(t, 30)
	a := send(t, s, "matt", "ramesh", KindRequest)
	send(t, s, "matt", "david", KindRequest, inThread(a.Thread))
	send(t, s, "matt", "david", KindQuestion, inThread(a.Thread))
	if w := summary(t, s, a.Thread).WaitingOn; !reflect.DeepEqual(w, []string{"david", "ramesh"}) {
		t.Fatalf("waiting on = %v", w)
	}
}

func TestSameMillisecondCurrency(t *testing.T) {
	for i := 0; i < 50; i++ {
		s := newStore(t, 30)
		req := send(t, s, "matt", "ramesh", KindRequest)
		send(t, s, "matt", "david", KindRequest, inThread(req.Thread))
		send(t, s, "ramesh", "matt", KindResponse, replyTo(req.ID))
		send(t, s, "david", "matt", KindVerified, replyTo(lastChange(t, s, req.Thread)))
		if nc := summary(t, s, req.Thread).NotCurrent; len(nc) != 0 {
			t.Fatalf("run %d: not current = %v", i, nc)
		}
	}
}

func TestOldDataStillCloses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	old := `[
  {"id":"h_01a2b8420b08_aee343","thread":"t_01a2b8420b08_aee343","from":"api","to":"web","kind":"request","title":"T","body":"b","hop":0,"max_hops":30,"status":"completed","created_at":"2026-12-27T16:07:45Z"},
  {"id":"h_01a2b8423b93_15880a","thread":"t_01a2b8420b08_aee343","reply_to":"h_01a2b8420b08_aee343","from":"web","to":"api","kind":"response","title":"R","body":"b","hop":1,"max_hops":30,"status":"pending","created_at":"2026-12-27T16:07:58Z"}
]`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, 30)
	if err != nil {
		t.Fatal(err)
	}
	sum := summary(t, s, "t_01a2b8420b08_aee343")
	if sum.Status != ThreadOpen || !reflect.DeepEqual(sum.Participants, []string{"api", "web"}) || sum.Hop != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	done, err := try(s, "api", "web", KindDone, replyTo("h_01a2b8423b93_15880a"))
	if err != nil || done.Hop != 2 {
		t.Fatalf("done = %+v, %v", done, err)
	}
}

// An agent that reports the whole system verified has answered every ask it
// had read in that task, whichever one it replied to.
func TestVerifiedCompletesClaimedRequestsToSender(t *testing.T) {
	s := newStore(t, 30)
	ask := send(t, s, "david", "ramesh", KindRequest)
	change := send(t, s, "matt", "ramesh", KindResponse, inThread(ask.Thread))
	unread := send(t, s, "matt", "ramesh", KindQuestion, inThread(ask.Thread))
	s.Claim(ask.ID, "ramesh")
	s.Claim(change.ID, "ramesh")
	send(t, s, "ramesh", "david", KindVerified, replyTo(change.ID))
	if got, _ := s.Get(ask.ID, ""); got.Status != StatusCompleted {
		t.Fatalf("david's request is %s after ramesh verified", got.Status)
	}
	if got, _ := s.Get(unread.ID, ""); got.Status != StatusPending {
		t.Fatalf("a question ramesh has not read is %s", got.Status)
	}
}

// Reports an agent has read (response, verified, answer) need no reply of
// their own: posting in the task settles them.
func TestPostingSettlesReportsAlreadyRead(t *testing.T) {
	s := newStore(t, 30)
	ask := send(t, s, "david", "matt", KindRequest)
	report := send(t, s, "matt", "david", KindResponse, replyTo(ask.ID))
	other := send(t, s, "david", "ramesh", KindRequest)
	s.Claim(report.ID, "david")
	s.Claim(other.ID, "ramesh")
	send(t, s, "david", "ramesh", KindRequest, inThread(ask.Thread))
	if got, _ := s.Get(report.ID, ""); got.Status != StatusCompleted {
		t.Fatalf("matt's report is %s after david moved on in the task", got.Status)
	}
	if got, _ := s.Get(other.ID, ""); got.Status != StatusClaimed {
		t.Fatalf("a request in another task is %s", got.Status)
	}
	// a request the agent has read is not settled by posting something else
	req2 := send(t, s, "matt", "david", KindRequest, inThread(ask.Thread))
	s.Claim(req2.ID, "david")
	send(t, s, "david", "ramesh", KindAnswer, inThread(ask.Thread))
	if got, _ := s.Get(req2.ID, ""); got.Status != StatusClaimed {
		t.Fatalf("an unanswered request is %s", got.Status)
	}
}

// lastChange is the id of the latest response in a thread: what a verified
// must answer.
func lastChange(t *testing.T, s *Store, thread string) string {
	t.Helper()
	list, _ := s.Thread(thread, "")
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Kind == KindResponse {
			return list[i].ID
		}
	}
	t.Fatal("no response in the thread")
	return ""
}

// I1: an agent that changed something has answered the asks it had read.
func TestResponseSettlesClaimedRequests(t *testing.T) {
	s := newStore(t, 30)
	ask := send(t, s, "david", "ramesh", KindRequest)
	s.Claim(ask.ID, "ramesh")
	routed := send(t, s, "ramesh", "matt", KindRequest, inThread(ask.Thread))
	fix := send(t, s, "matt", "ramesh", KindResponse, replyTo(routed.ID))
	s.Claim(fix.ID, "ramesh")
	send(t, s, "ramesh", "david", KindResponse, replyTo(fix.ID)) // ramesh had to change something too
	if got, _ := s.Get(ask.ID, ""); got.Status != StatusCompleted {
		t.Fatalf("david's request is %s after ramesh reported his change", got.Status)
	}
	send(t, s, "matt", "david", KindVerified, replyTo(lastChange(t, s, ask.Thread)))
	if _, err := try(s, "david", "ramesh", KindDone, inThread(ask.Thread)); err != nil {
		t.Fatalf("done refused although everyone reported: %v", err)
	}
}

// I3: a close settles everything still unread in the task, so no agent is
// handed work in a task that is already closed.
func TestDoneSettlesOtherPendingWork(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	unread := send(t, s, "matt", "ramesh", KindRequest, inThread(thread))
	send(t, s, "human", "matt", KindDone, inThread(thread))
	if got, _ := s.Get(unread.ID, ""); got.Status != StatusCompleted {
		t.Fatalf("an unread request in a closed task is %s", got.Status)
	}
	work := s.ListWork("ramesh", StatusPending)
	if len(work) != 1 || work[0].Kind != KindDone {
		t.Fatalf("ramesh's pending work = %+v, want only the close", work)
	}
}

// I3: a call for a person is delivered before older work.
func TestNeedsHumanIsDeliveredFirst(t *testing.T) {
	s := newStore(t, 30)
	thread, _, _ := threeWay(t, s)
	send(t, s, "matt", "ramesh", KindRequest, inThread(thread))
	send(t, s, "david", "matt", KindNeedsHuman, inThread(thread))
	work := s.ListWork("ramesh", StatusPending)
	if len(work) != 2 || work[0].Kind != KindNeedsHuman {
		t.Fatalf("ramesh's pending work = %+v, want the call for a person first", work)
	}
}

// I7: verified has to answer the latest change, or it confirms something the
// agent never tested.
func TestVerifiedMustAnswerLatestChange(t *testing.T) {
	s := newStore(t, 30)
	ask := send(t, s, "david", "ramesh", KindRequest)
	send(t, s, "david", "matt", KindRequest, inThread(ask.Thread))
	change := send(t, s, "matt", "david", KindResponse, inThread(ask.Thread)) // lands while ramesh is testing
	_, err := try(s, "ramesh", "david", KindVerified, replyTo(ask.ID))
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), change.ID) || !strings.Contains(err.Error(), "reply_to") {
		t.Fatalf("a verified against an older state: %v", err)
	}
	if _, err := try(s, "ramesh", "david", KindVerified, inThread(ask.Thread)); !errors.Is(err, ErrConflict) {
		t.Fatalf("a verified that names nothing: %v", err)
	}
	send(t, s, "ramesh", "david", KindVerified, replyTo(change.ID))
	// the agent that made the latest change may confirm without naming it
	send(t, s, "matt", "david", KindVerified, inThread(ask.Thread))
}
