package server_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/server"
	"github.com/dsandor/handoff/internal/store"
)

const tokD = "dddddddddddddddddddddddd"

// three starts a server with agents api, web and data, plus the human.
func three(t *testing.T) (api, web, data, human *client.Client) {
	t.Helper()
	st, err := store.Open("", 60)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.New(st, map[string]string{"api": tokA, "web": tokB, "data": tokD, "human": tokH}, server.Options{}))
	t.Cleanup(ts.Close)
	mk := func(tok string) *client.Client { return &client.Client{BaseURL: ts.URL, Token: tok, HTTP: ts.Client()} }
	return mk(tokA), mk(tokB), mk(tokD), mk(tokH)
}

func TestSendToAll(t *testing.T) {
	api, web, data, human := three(t)
	ctx := context.Background()
	h, err := api.Send(ctx, store.Handoff{To: "all", Kind: "fyi", Title: "schema change", Body: "sector is now nullable"})
	if err != nil || h.Kind != "fyi" {
		t.Fatalf("send: %+v, %v", h, err)
	}
	for name, c := range map[string]*client.Client{"web": web, "data": data} {
		list, err := c.FYIs(ctx)
		if err != nil || len(list) != 1 || list[0].From != "api" || list[0].Thread != h.Thread {
			t.Fatalf("%s fyi = %+v, %v", name, list, err)
		}
	}
	if list, _ := api.FYIs(ctx); len(list) != 0 {
		t.Fatalf("the sender got its own fyi: %+v", list)
	}
	if list, _ := human.Inbox(ctx, "all", 0); len(list) != 0 {
		t.Fatalf("the human got an fyi: %+v", list)
	}
}

func TestAllOnlyForFYI(t *testing.T) {
	api, _, _, _ := three(t)
	_, err := api.Send(context.Background(), store.Handoff{To: "all", Kind: "request", Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "fyi") {
		t.Fatalf("err = %v", err)
	}
}

func TestAllWithNobodyElse(t *testing.T) {
	st, _ := store.Open("", 60)
	ts := httptest.NewServer(server.New(st, map[string]string{"api": tokA, "human": tokH}, server.Options{}))
	defer ts.Close()
	api := &client.Client{BaseURL: ts.URL, Token: tokA, HTTP: ts.Client()}
	_, err := api.Send(context.Background(), store.Handoff{To: "all", Kind: "fyi", Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "nobody else") {
		t.Fatalf("err = %v", err)
	}
}

func TestJoinAndReadOverHTTP(t *testing.T) {
	api, web, data, _ := three(t)
	ctx := context.Background()
	req, err := api.Send(ctx, store.Handoff{To: "web", Title: "add field", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	joined, err := data.Send(ctx, store.Handoff{To: "api", Thread: req.Thread, Title: "the column is null", Body: "b"})
	if err != nil || joined.Thread != req.Thread || joined.Hop != 1 {
		t.Fatalf("join: %+v, %v", joined, err)
	}
	list, err := data.Thread(ctx, req.Thread)
	if err != nil || len(list) != 2 {
		t.Fatalf("a third agent reading the thread: %v, %v", list, err)
	}
	sum, err := web.ThreadSummary(ctx, req.Thread)
	if err != nil || strings.Join(sum.Participants, ",") != "api,data,web" || strings.Join(sum.WaitingOn, ",") != "api,web" {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	// the secret guard still applies to a handoff that joins a thread
	if _, err := data.Send(ctx, store.Handoff{To: "api", Thread: req.Thread, Title: "t", Body: "key AKIAIOSFODNN7EXAMPLE"}); err == nil {
		t.Fatal("a secret was accepted")
	}
}

func TestInboxFYIFilter(t *testing.T) {
	api, web, _, _ := three(t)
	ctx := context.Background()
	if _, err := api.Send(ctx, store.Handoff{To: "web", Kind: "fyi", Title: "note", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	// a wait is for work: an fyi alone does not end it
	start := time.Now()
	list, err := web.Inbox(ctx, "pending", time.Second)
	if err != nil || len(list) != 0 || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("wait returned %+v after %s, %v", list, time.Since(start), err)
	}
	req, _ := api.Send(ctx, store.Handoff{To: "web", Title: "work", Body: "b"})
	if list, _ := web.Inbox(ctx, "pending", time.Second); len(list) != 1 || list[0].ID != req.ID {
		t.Fatalf("wait with work pending = %+v", list)
	}
	if list, _ := web.Inbox(ctx, "pending", 0); len(list) != 2 {
		t.Fatalf("plain inbox = %+v, want the fyi and the request", list)
	}
	if list, _ := web.FYIs(ctx); len(list) != 1 || list[0].Kind != "fyi" {
		t.Fatalf("FYIs = %+v", list)
	}
}

// I2: the human can stop a task whose opener no longer has a token.
func TestHumanStopsTaskWhenAgentLeft(t *testing.T) {
	api, _, _, human := three(t)
	ctx := context.Background()
	req, _ := api.Send(ctx, store.Handoff{To: "web", Title: "T", Body: "b"})
	if _, err := human.Send(ctx, store.Handoff{To: "gone", Kind: "done", Thread: req.Thread, Title: "Stopped", Body: "b"}); err != nil {
		t.Fatalf("human close addressed to a departed agent: %v", err)
	}
	if sum, _ := api.ThreadSummary(ctx, req.Thread); sum.Status != store.ThreadDone {
		t.Fatalf("status = %s", sum.Status)
	}
	if _, err := human.Send(ctx, store.Handoff{To: "gone", Kind: "note", Title: "n", Body: "b"}); err == nil {
		t.Fatal("a note to an unknown agent was accepted")
	}
	if _, err := api.Send(ctx, store.Handoff{To: "gone", Title: "n", Body: "b"}); err == nil {
		t.Fatal("an agent's handoff to an unknown agent was accepted")
	}
}
