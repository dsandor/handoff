package format

import (
	"strings"
	"testing"

	"github.com/dsandor/handoff/internal/store"
)

func TestSafeThreadID(t *testing.T) {
	for _, ok := range []string{"t_01a2b8420b08_aee343", "t_0_a"} {
		if !SafeThreadID(ok) {
			t.Fatalf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "../evil", "t_../../x", "t_01a2_ae/..", "t_01a2_aee343.md", "h_01a2b8420b08_aee343", "t_01A2_AE", "t_01a2_ae\n"} {
		if SafeThreadID(bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestTaskSummary(t *testing.T) {
	sum := store.ThreadSummary{ID: "t_1_a", OpenedBy: "david", Status: store.ThreadOpen, Hop: 4, MaxHops: 60,
		Participants: []string{"david", "matt", "ramesh"}, WaitingOn: []string{"matt"},
		Current: []string{"david"}, NotCurrent: []string{"matt", "ramesh"}}
	got := TaskSummary(sum, "ramesh")
	for _, want := range []string{"david (opened it)", "matt", "ramesh (you)", "waiting on: matt", "not confirmed since the last change: matt, ramesh", "hop 4 of 60"} {
		if !strings.Contains(got, want) {
			t.Fatalf("summary lacks %q:\n%s", want, got)
		}
	}
	sum.HumanAsked = true
	if !strings.Contains(TaskSummary(sum, "ramesh"), "A person was asked for") {
		t.Fatal("summary does not say a person was asked for")
	}
}

func TestNextStepsNamesTheSender(t *testing.T) {
	h := store.Handoff{ID: "h_1_a", Thread: "t_1_a", From: "matt", To: "ramesh", Kind: store.KindRequest}
	got := NextSteps(h, nil)
	for _, want := range []string{`to: "matt"`, `reply_to: "h_1_a"`, `"verified"`, `"answer"`, `thread: "t_1_a"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("next steps lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "peer") {
		t.Fatalf("next steps still talk about a single peer:\n%s", got)
	}
}

func TestNextStepsForOpenerOnVerified(t *testing.T) {
	h := store.Handoff{ID: "h_2_b", Thread: "t_1_a", From: "ramesh", To: "david", Kind: store.KindVerified}
	all := &store.ThreadSummary{ID: "t_1_a", OpenedBy: "david", Status: store.ThreadOpen,
		Participants: []string{"david", "matt", "ramesh"}, Current: []string{"david", "matt", "ramesh"}}
	if got := NextSteps(h, all); !strings.Contains(got, `kind: "done"`) || !strings.Contains(got, `reply_to: "h_2_b"`) {
		t.Fatalf("everyone confirmed, the opener should be told to close:\n%s", got)
	}
	waiting := &store.ThreadSummary{ID: "t_1_a", OpenedBy: "david", Status: store.ThreadOpen,
		Participants: []string{"david", "matt", "ramesh"}, NotCurrent: []string{"matt"}}
	got := NextSteps(h, waiting)
	if !strings.Contains(got, "matt") || strings.Contains(got, `kind: "done"`) {
		t.Fatalf("matt is outstanding, the opener must not be told to close:\n%s", got)
	}
	// an agent that did not open the task is never told to close it
	other := store.Handoff{ID: "h_3_c", Thread: "t_1_a", From: "ramesh", To: "matt", Kind: store.KindVerified}
	if got := NextSteps(other, all); strings.Contains(got, `kind: "done"`) {
		t.Fatalf("a non-opener was told to close:\n%s", got)
	}
}

func TestNextStepsOnResponse(t *testing.T) {
	h := store.Handoff{ID: "h_4_d", Thread: "t_1_a", From: "matt", To: "ramesh", Kind: store.KindResponse}
	got := NextSteps(h, &store.ThreadSummary{ID: "t_1_a", OpenedBy: "david", Participants: []string{"david", "matt", "ramesh"}})
	if !strings.Contains(got, "matt reports a change") || !strings.Contains(got, `kind: "verified"`) || !strings.Contains(got, `to: "david"`) {
		t.Fatalf("a response should send the receiver to verify and report to the opener:\n%s", got)
	}
}

func TestFYIHasNoInstructions(t *testing.T) {
	got := FYI(store.Handoff{ID: "h_5_e", Thread: "t_9_z", From: "matt", To: "david", Kind: store.KindFYI, Title: "sector is nullable", Body: "since today"})
	if !strings.Contains(got, "FYI from matt") || !strings.Contains(got, "sector is nullable") || !strings.Contains(got, "since today") || strings.Contains(got, "handoff_send") {
		t.Fatalf("fyi = %q", got)
	}
}

func TestThreadLine(t *testing.T) {
	got := ThreadLine(store.ThreadSummary{ID: "t_1_a", Title: "T", Status: store.ThreadOpen, Hop: 4, MaxHops: 60,
		Participants: []string{"david", "matt", "ramesh"}, WaitingOn: []string{"matt"}, NotCurrent: []string{"ramesh"}})
	for _, want := range []string{"t_1_a [open] hop 4/60", "david, matt, ramesh", "waiting on: matt", "not confirmed: ramesh"} {
		if !strings.Contains(got, want) {
			t.Fatalf("line lacks %q: %s", want, got)
		}
	}
	// two agents keep the old shape
	if got := ThreadLine(store.ThreadSummary{ID: "t_1_a", Title: "T", Status: store.ThreadOpen, Hop: 1, MaxHops: 60, Participants: []string{"api", "web"}}); !strings.Contains(got, "hop 1/60 api<->web: T") {
		t.Fatalf("two-agent line = %s", got)
	}
}

// I4: the opener is never told to send verified; it closes or asks.
func TestOpenerOnResponse(t *testing.T) {
	h := store.Handoff{ID: "h_4_d", Thread: "t_1_a", From: "web", To: "api", Kind: store.KindResponse}
	clear := &store.ThreadSummary{ID: "t_1_a", OpenedBy: "api", Participants: []string{"api", "web"}, Current: []string{"api", "web"}}
	got := NextSteps(h, clear)
	if strings.Contains(got, `kind: "verified"`) || !strings.Contains(got, `kind: "done"`) || !strings.Contains(got, `to: "web"`) {
		t.Fatalf("opener, nobody outstanding:\n%s", got)
	}
	stale := &store.ThreadSummary{ID: "t_1_a", OpenedBy: "api", Participants: []string{"api", "data", "web"}, NotCurrent: []string{"data"}}
	got = NextSteps(h, stale)
	if strings.Contains(got, `kind: "verified"`) || !strings.Contains(got, "to verify: data") {
		t.Fatalf("opener, data unconfirmed and not asked:\n%s", got)
	}
}

// I5: after an answer the result goes to whoever asked for the work.
func TestAnswerDoesNotRedirectTheResult(t *testing.T) {
	h := store.Handoff{ID: "h_6_f", Thread: "t_1_a", From: "matt", To: "ramesh", Kind: store.KindAnswer}
	got := NextSteps(h, nil)
	if strings.Contains(got, `to: "matt"`) || !strings.Contains(got, "whoever asked you for the work") {
		t.Fatalf("after an answer:\n%s", got)
	}
}

// I6: the opener is told exactly who still has to be asked.
func TestOpenerToldWhoToAsk(t *testing.T) {
	h := store.Handoff{ID: "h_2_b", Thread: "t_1_a", From: "ramesh", To: "david", Kind: store.KindVerified}
	sum := &store.ThreadSummary{ID: "t_1_a", OpenedBy: "david", Participants: []string{"david", "matt", "ramesh", "zoe"},
		WaitingOn: []string{"zoe"}, NotCurrent: []string{"matt", "zoe"}}
	got := NextSteps(h, sum)
	if !strings.Contains(got, "to verify: matt") || strings.Contains(got, "to verify: matt, zoe") || !strings.Contains(got, "zoe is already working") {
		t.Fatalf("who to ask:\n%s", got)
	}
}
