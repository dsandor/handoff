# Shared Tasks Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Three or more agents can work in one task: any agent addresses any other by name, everyone can read every task, and a task closes only when every agent that took part has confirmed against the latest change.

**Architecture:** A handoff stays one sender to one recipient, so inbox, claim and reply are untouched. The store's rules change: who may post into a thread, who may read it, how hops are counted, and when `done` is accepted. Two kinds are added (`verified`, `fyi`). Delivery text gains a short task summary so an agent joining late can act.

**Tech Stack:** Go 1.22 standard library; the existing Claude Code plugin (markdown skill and commands); embedded dashboard HTML.

**Spec:** `docs/superpowers/specs/2026-12-27-shared-tasks-design.md`

## Global Constraints

- Go standard library only.
- A handoff has exactly one sender and one recipient. `to: "all"` is accepted only for `fyi` and is expanded by the server.
- Two-agent behaviour is unchanged, apart from the default hop limit (30 becomes 60) and `to` inference preferring the handoff being answered over the default peer.
- Existing guarantees stay: identity from tokens, secret guard, the human's note and close, a closed task refuses new handoffs, only the opener sends `done`.
- An existing `handoffs.json` loads unchanged.
- The HTTP API and code keep the word "thread"; agent-facing text says "task".
- No commit, push or tag steps: the owner asks for those. Each task ends with `make test` passing.
- Plugin version becomes `0.4.0` (`plugin/.claude-plugin/plugin.json`). The launcher fetches the release matching the plugin version, so this version must be tagged when it is pushed; say so in the final report.

## Review Focus

1. **Two handoffs in the same millisecond.** Ids sort by millisecond then random, so "latest response" must not be decided by id. A sequence number decides. Test in Task 1 and Task 2.
2. **An agent that left** (removed from the tokens file) took part in a task: it can never confirm. The refusal must say the human operator can close the task. Test in Task 2.
3. **Data from 0.3:** handoffs without a sequence number, and an open two-agent thread, must load and still close. Test in Task 2.
4. **`fyi` to `all` with nobody else on the server.** It must be refused with a clear message, not stored for nobody. Test in Task 3.
5. **Answering a handoff addressed to someone else** (now allowed) must not mark that handoff completed; only its recipient's reply does. Test in Task 1.

---

## File Structure

| File | Change |
|---|---|
| `internal/store/store.go` | Sequence numbers, new kinds, open posting and reading, task-wide hops, wait ignores `fyi` |
| `internal/store/task.go` (new) | Who takes part, who is current, close rule, notices, summary |
| `internal/store/store_test.go`, `task_test.go` (new) | Store rule tests (the store has none today) |
| `internal/server/server.go` | `thread` passthrough, `all` fan-out, inbox `fyi` filter, summary in thread response |
| `internal/client/client.go` | `FYIs`, `ThreadSummary` |
| `internal/format/format.go` | Delivery text for many agents, task summary, `fyi` rendering |
| `internal/mcp/mcp.go` | Tool schema, `to` inference, `Receive` adds summary and `fyi`s |
| `internal/hook/hook.go` | SessionStart shows and completes `fyi`s |
| `cmd/handoff/main.go` | `send -thread`, `to` inference, `-max-hops` default 60, thread listing |
| `internal/setup/setup.go` | Wording for more than one other agent |
| `internal/hook/e2e_test.go` | Three-agent loop |
| `internal/server/dashboard.html`, `plugin/skills/handoff-protocol/SKILL.md`, `plugin/commands/{start,status,send}.md`, `README.md`, `plugin/.claude-plugin/plugin.json` | Text, dashboard, version |

---

### Task 1: Open posting, open reading, task-wide hops

**Files:**
- Modify: `internal/store/store.go`
- Test: `internal/store/store_test.go` (new)

**Interfaces:**
- Produces:
  ```go
  const (
      KindVerified = "verified" // tested the whole system against the latest changes; changed nothing
      KindAnswer   = "answer"   // a reply that changed and tested nothing (answering a question, or "not my side")
      KindFYI      = "fyi"      // information; nothing is asked
      ThreadInfo   = "info"     // a thread holding only fyi and notes
  )
  // Handoff gains:
  Seq    int64 `json:"seq,omitempty"`    // order of creation across the store
  Notice bool  `json:"notice,omitempty"` // server-made copy of a done/needs_human for another agent (Task 2)
  func before(a, b *Handoff) bool // by Seq when both are set, else by ID
  ```
- `Create` changes:
  - `Seq` is assigned as one more than the highest in the store. `Open` computes the highest on load.
  - With no `ReplyTo`, a non-empty `h.Thread` joins that thread: it must exist (`ErrNotFound`) and be open (`ErrConflict`, same message as today). An empty `h.Thread` starts a new thread, which must begin with `request`, `note` or `fyi`.
  - The "not a participant" check on `ReplyTo` is removed.
  - `ReplyTo` still marks the parent completed only when `parent.To == h.From`.
  - Hop: `h.Hop` = number of handoffs already in the thread that count (not human, not `fyi`, not `Notice`). A handoff that does not count gets that same number without adding to it. The limit check is unchanged in meaning: a counting handoff is refused once the thread holds `maxHops` counting handoffs, except `done` and `needs_human`.
  - `fyi`, `verified` and `answer` are valid kinds. `note` stays human-only. `answer` counts as a hop.
  - The opener of a thread is the sender of its first counting handoff (so a thread that began as an `fyi` gets an opener when someone first posts a `request` into it). `ThreadSummary.OpenedBy` is that agent, or the first handoff's sender while nothing counts. The "only the opener sends done" check uses it. `done` in a thread where nothing counts is refused (`ErrInvalid`: an info thread has nothing to close).
- Reading: `Get`, `Thread`, `Threads` and `Search` return everything to any agent. Remove `canSee` and the member checks.
- All sorting of handoffs inside a thread uses `before`.

- [ ] **Step 1: Write failing tests** in `store_test.go` (`store.Open("", 30)` unless noted; helper `send(t, s, from, to, kind, title string, opts ...func(*Handoff)) Handoff`):
  - `TestThirdAgentJoinsByThread`: matt→ramesh request; david sends a request to matt with `Thread` set to that thread; it is stored in the same thread.
  - `TestJoinUnknownOrClosedThread`: unknown thread id gives `ErrNotFound`; after `done`, joining gives `ErrConflict`.
  - `TestAnyAgentMayReplyTo`: matt→ramesh request; david replies to it with `ReplyTo`; no error.
  - `TestReplyByNonRecipientDoesNotComplete` (Review Focus 5): after david's reply, the request to ramesh is still `pending`; after ramesh's reply it is `completed`.
  - `TestEveryoneReads`: david, who is on no handoff in the thread, gets it from `Get`, `Thread`, `Threads` and `Search`; `List("david", "")` is empty.
  - `TestHopsCountAcrossTheTask`: matt→ramesh request (hop 0), ramesh→matt response (1), david→matt request by `Thread` (2), matt→david response (3).
  - `TestHopLimitSpansTheTask`: `Open("", 3)`; three counting handoffs across three agents; a fourth `response` gives `ErrHopLimit`; `needs_human` is accepted.
  - `TestFYIDoesNotCount`: an `fyi` in a thread does not change the next counting handoff's hop; a new thread may start with `fyi` and `Threads` reports its status as `info`.
  - `TestSeqOrdersSameMillisecond` (Review Focus 1): create 50 handoffs in a loop; `Thread` returns them in creation order every time.
  - `TestSeqContinuesAfterReload`: with a temp file, create two, reopen, create one; its `Seq` is 3.
- [ ] **Step 2:** `go test ./internal/store/` fails.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./...` passes. The server test that checks a third party cannot read a thread, if one exists, is changed to assert it can, with a ledger note.

### Task 2: Taking part, being current, closing

**Files:**
- Create: `internal/store/task.go`
- Modify: `internal/store/store.go` (`Create`, `Threads`, `ThreadSummary`)
- Test: `internal/store/task_test.go` (new)

**Interfaces:**
- Consumes: Task 1's `before`, kinds, `Notice`.
- Produces:
  ```go
  // ThreadSummary gains:
  WaitingOn  []string `json:"waiting_on,omitempty"`  // agents with a pending or claimed request/question
  Current    []string `json:"current,omitempty"`     // taking part and confirmed against the latest change
  NotCurrent []string `json:"not_current,omitempty"` // taking part, not the opener, not confirmed
  HumanAsked bool     `json:"human_asked,omitempty"` // a needs_human with no later handoff from the human
  func (s *Store) Summary(thread string) (ThreadSummary, error) // ErrNotFound if no such thread
  ```
- Rules, all computed from the thread's handoffs, ignoring human handoffs and `Notice` copies:
  - **Takes part:** sent a `request`, `response`, `question`, `answer` or `verified`, or was sent a `request` or `question`. Receiving `fyi`, `response`, `verified`, `done` or `needs_human` alone does not count. `Participants` is this set, sorted, opener included.
  - **Latest change:** the last `response` in the thread by anyone.
  - **`answer` is neutral:** it is never the latest change and never makes its sender current.
  - **Current:** the agent has a `response` or `verified` that is not before the latest change. With no `response` in the thread, any `verified` makes it current. The opener is never listed in `NotCurrent`.
  - **Open work:** a `request` or `question` whose status is `pending` or `claimed`.
- `done` from the opener (not the human) is refused with `ErrConflict` when there is open work or anyone is in `NotCurrent`. The handoff named by `ReplyTo` is not open work if the sender is its recipient. The message lists both, in this shape: `cannot close task <id> yet: waiting for ramesh to answer h_…; david has not confirmed since the last change (h_… by matt). Ask them to verify the whole system and send kind=verified, then send done again. The human operator can close it from the dashboard.`
- The human's `done` skips the rule, as it skips the opener rule today.
- **Notices:** when a `done` or `needs_human` is stored, the store also stores a copy for every other agent taking part (not the sender, not the recipient): same thread, kind, title, body and `From`, `Notice: true`, status `pending`. Notices are created in the same save as the original and wake their recipients.
- `Threads` status: `done` if any `done` exists; `needs_human` if the last counting handoff is `needs_human`; `info` if nothing counts; else `open`. `BallWith` stays as the recipient of the last counting handoff, for compatibility.

- [ ] **Step 1: Write failing tests** in `task_test.go` (agents `matt`, `ramesh`, `david`; `matt` opens unless said):
  - `TestTwoAgentCloseUnchanged`: request, response, `done` accepted.
  - `TestCloseBlockedByOpenRequest`: matt→ramesh request, matt→david request; ramesh responds, david does not; `done` gives `ErrConflict` naming `david` and the open handoff id.
  - `TestCloseBlockedUntilVerified`: matt→ramesh request; ramesh `response`; david joins with a request to matt, matt `response`; now ramesh is not current: `done` refused naming `ramesh` and containing `has not confirmed since the last change`; ramesh sends `verified` to matt; david sends `verified`; `done` accepted.
  - `TestLaterResponseMakesOthersStale`: all current; then ramesh sends a `response`; `Summary` lists matt's-side others in `NotCurrent` except ramesh; after they send `verified`, all current.
  - `TestReverifyRequestDoesNotMakeStale`: all current; matt sends david a `request` to re-verify; david answers `verified`; ramesh is still current.
  - `TestOnlyOpenerClosesStill`: ramesh's `done` gives `ErrForbidden` with today's message.
  - `TestHumanClosesRegardless`: `SetObserver("human")`; with open work and a stale agent, the human's `done` is accepted.
  - `TestRefusalMentionsHuman` (Review Focus 2): a refusal message contains `The human operator can close it`.
  - `TestFYIRecipientDoesNotTakePart`: david only received an `fyi`; `Participants` lacks david and `done` is not blocked by him.
  - `TestDoneNotifiesOthers`: three agents take part; matt's `done` to ramesh; `List("david", "pending")` holds one `done` with `Notice == true`; ramesh's inbox holds exactly one `done`; a blocked `Wait` for david returns.
  - `TestNeedsHumanNotifiesOthers`: same for `needs_human` sent by david to matt; ramesh gets a notice.
  - `TestNoticesDoNotCount`: notices change neither the hop count nor `Participants`.
  - `TestAnswerIsNeutral`: all current; ramesh sends an `answer`; nobody becomes stale; an agent whose only handoff is an `answer` takes part and is not current.
  - `TestHumanAskedIsSticky`: david sends `needs_human`; ramesh then posts a `response`; status is `open` again but `HumanAsked` is still true; after the human's `note` it is false.
  - `TestInfoThreadBecomesTask`: matt starts a thread with `fyi`; `done` there is refused; ramesh posts a `request` to matt in it; `OpenedBy` is `ramesh`, status `open`, and only ramesh may send `done`.
  - `TestSummaryWaitingOn`: `WaitingOn` lists agents with pending or claimed requests, sorted, each once.
  - `TestSameMillisecondCurrency` (Review Focus 1): ramesh `response` then david `verified` created back to back; david is current. Repeat 50 times.
  - `TestOldDataStillCloses` (Review Focus 3): write a `handoffs.json` with two handoffs that have no `seq` (request api→web, response web→api, ids in time order); `Open` it; `Threads` shows it open with both taking part; api's `done` is accepted.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement `task.go` (pure functions over a sorted slice of the thread's handoffs, called with the store lock held) and the `Create` and `Threads` changes.
- [ ] **Step 4:** `go test -race ./...` passes.

### Task 3: `fyi`, `all`, and the HTTP surface

**Files:**
- Modify: `internal/store/store.go` (`Wait`, `List`), `internal/server/server.go`, `internal/client/client.go`, `cmd/handoff/main.go` (`-max-hops` default)
- Test: `internal/store/store_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Produces:
  ```go
  // store
  func (s *Store) Wait(ctx context.Context, agent string) []Handoff // unchanged signature; returns only work (not fyi), and an fyi alone does not end the wait
  func (s *Store) ListWork(agent, status string) []Handoff          // List without fyi
  func (s *Store) ListFYI(agent, status string) []Handoff
  func (s *Store) Broadcast(h Handoff, to []string) ([]Handoff, error) // one fyi per recipient, same thread, one save
  // client
  func (c *Client) FYIs(ctx context.Context) ([]store.Handoff, error)                 // pending fyi addressed to me
  func (c *Client) ThreadSummary(ctx context.Context, id string) (store.ThreadSummary, error)
  ```
- HTTP:
  - `POST /v1/handoffs` passes `thread` through to the store. `to: "all"` requires `kind: "fyi"` (400 otherwise) and is expanded to every known agent except the sender and the human, sorted; with nobody to tell it answers 400 `nobody else is on this server to tell`. The response is the first handoff created.
  - `GET /v1/inbox`: new query `fyi=exclude|only|include`. Default `include`, except when `wait` is greater than zero, where it is `exclude`. `only` returns just `fyi`.
  - `GET /v1/threads/{id}` adds `"summary": <ThreadSummary>` beside `"handoffs"`.
- `Client.Inbox` with a wait keeps returning only work, so the Stop hook, `handoff_wait` and `handoff watch` need no change to stay correct.
- `serve -max-hops` default becomes 60.

- [ ] **Step 1: Write failing tests:**
  - store: `TestFYIDoesNotEndWait`: david waits; an `fyi` to david arrives; the wait is still blocked after 200ms; a `request` then ends it and the returned list holds only the request. `TestBroadcast`: three recipients get one `fyi` each in one thread, none takes part.
  - server (three agents `api`, `web`, `data` plus `human`): `TestSendToAll`: `fyi` to `all` from api reaches web and data, not api, not human. `TestAllOnlyForFYI`: `request` to `all` is 400. `TestAllWithNobodyElse` (Review Focus 4): a server with one agent answers 400 containing `nobody else`. `TestJoinThreadOverHTTP`: data posts with `thread` into api↔web's thread. `TestThirdAgentReadsOverHTTP`: data reads that thread and the response carries `summary.participants`. `TestInboxFYIFilter`: `fyi=only`, `fyi=exclude`, default, and wait.
  - If an existing server test asserts a third agent is forbidden from a thread, replace that assertion and note it in the ledger.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./...` passes.

### Task 4: What an agent is told and how it addresses others

**Files:**
- Modify: `internal/format/format.go`, `internal/mcp/mcp.go`, `internal/hook/hook.go`, `cmd/handoff/main.go` (`send`, `threads`)
- Test: `internal/format/format_test.go`, `internal/mcp/mcp_test.go`

**Interfaces:**
- Consumes: Task 3's `FYIs`, `ThreadSummary`.
- Produces:
  ```go
  // format
  func TaskSummary(t store.ThreadSummary, me string) string // a few lines: who takes part, waiting on, confirmed / not confirmed, hop n of max
  func FYI(h store.Handoff) string                          // "FYI from matt — <title>" + body, no instructions
  // mcp
  func Receive(ctx context.Context, c *client.Client, h store.Handoff, more int) (string, error) // unchanged signature
  func ResolveTo(ctx context.Context, c *client.Client, to, replyTo, peer string) (string, error)
  ```
- `ResolveTo` order: explicit `to`; else the sender of the `replyTo` handoff (for a human note, today's `otherAgent`); else `peer`; else, if exactly one other agent exists, that agent; else an error: `say who this is for: pass to=<name>. Agents here: data, web.` Used by `handoff_send` and by `handoff send` on the command line.
- `Receive`: after claiming, append `format.TaskSummary` for the handoff's thread, then every pending `fyi` rendered with `format.FYI` under a heading `Also, for your information:`, completing each. A `done` or `needs_human` (notice or not) is completed at once, as today.
- `format.NextSteps` by kind received:
  - `request`, `question`: today's text, with "the peer" replaced by the sender's name, `verified` added as a possible answer ("you tested the whole system against the latest changes and changed nothing"), and a line that a failure caused by another agent's system is sent to that agent as a `request` with `thread: "<id>"`.
  - `response`: "<from> reports a change. If you took part in this task, test the whole system on your side against it, then send `verified` (or a `request` to whoever must fix what you found)." If the receiver opened the task, add how to close and that `done` is refused until everyone is confirmed.
  - `verified`: "<from> confirms the whole system passes on their side." If the receiver opened the task and the summary shows nobody waiting or unconfirmed, tell it to send `done`; else say who is still outstanding.
  - `answer`: "<from> answered without changing anything." Then the same guidance as for a `request` if work remains for the receiver, else `handoff_complete`.
  - `done`, `needs_human`: today's text with the sender's name; a notice reads the same. For `needs_human`, add: do not send further handoffs in this task until a person tells you to.
- Stop hook and autopilot: today the hook turns autopilot off when it delivers a `done` or `needs_human`. New rule: `needs_human` always turns it off; `done` turns it off only when `Threads` shows no other task with status `open` in which this agent takes part. Add `TestDoneKeepsAutopilotWithOtherOpenTask` and `TestDoneStopsAutopilotWhenNothingElseOpen` to `internal/hook/e2e_test.go`.
- `handoff_send` schema: add `thread` ("id of an existing task to post into when you are not answering a specific handoff"); `kind` enum adds `verified`, `answer` and `fyi` with the meanings above; `to` description becomes "Agent name. Optional when answering with reply_to. `all` is allowed for fyi only." The description drops "the peer agent" for "another agent".
- `handoff_threads` output per task: id, status, hop, who takes part, and `waiting on: …` / `not confirmed: …` when non-empty. `handoff threads` on the command line prints the same.
- `handoff send` gains `-thread`.
- `SessionStart` hook: lists pending work as today, then shows pending `fyi`s in full with `format.FYI` and completes them.

- [ ] **Step 1: Write failing tests:**
  - `format_test.go`: `TestTaskSummary` (a summary with two unconfirmed and one waiting renders all three names and `hop 4 of 60`); `TestNextStepsNamesTheSender` (text for a `request` from `matt` contains `to: "matt"` and `verified` and `thread: "t_`); `TestNextStepsForOpenerOnVerified` (all confirmed: contains `kind: "done"`; one outstanding: names them and does not say to send done).
  - `mcp_test.go`, with an `httptest` server of three agents: `TestResolveTo` (each rung of the order, and the error listing `data, web`); `TestReplyGoesToSenderNotDefaultPeer` (peer is `web`, replying to a handoff from `data` goes to `data`); `TestSendWithThread`; `TestSendFYIToAll`; `TestReceiveIncludesSummaryAndFYIs` (a pending `fyi` is shown with the next received request and is then `completed`; the text contains `Also, for your information:` and the task summary).
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./...` passes, including the existing two-agent loop. Where that test asserts exact delivery text that changed, update the assertion and note it in the ledger.

### Task 5: Three-agent loop, end to end

**Files:**
- Modify: `internal/hook/e2e_test.go`

**Interfaces:**
- Consumes: everything above. No production code is expected; anything this test exposes is fixed in the task that owns it, with a ledger line.

- [ ] **Step 1: Write `TestThreeAgentLoop`**, in the style of `TestTwoAgentLoop` (MCP sessions and Stop hooks, autopilot on for all three, agents `matt`, `ramesh`, `david`). Because the existing helpers set the token and peer through process environment, give each agent a project directory with its own `.handoff/config.json` (Task: `config.Save`) and clear the `HANDOFF_*` variables, so each hook and session resolves its own identity. The story:
  1. david opens a task: `request` to matt ("ranking fails: column `sector` is null").
  2. matt's Stop hook delivers it; matt fixes and sends `response` to david, and an `fyi` to `all`.
  3. david's Stop hook delivers the response; its text includes the task summary. david sends ramesh a `request` in the same task to verify the coverage manager.
  4. ramesh's Stop hook delivers that request together with matt's `fyi`. ramesh finds a failure and, by the routing rule, sends a `request` to matt with `thread`.
  5. david tries `done`: refused, and the error names ramesh.
  6. matt fixes again: `response` to ramesh. ramesh sends `verified` to david (answering david's request). david sends `verified`? No: david is the opener; david sends `done`: refused, because matt's second `response` is newer than nothing from david's side is required, but ramesh's `verified` must be after it. Assert the order explicitly: ramesh's `verified` is sent after matt's second `response`, so `done` is now accepted.
  7. matt's and ramesh's Stop hooks each deliver a `done` (one of them a notice) and then report nothing further.
  Assertions: the task ends `done`; hop count equals the number of counting handoffs; `Participants` is the three agents; no agent's inbox has pending work; the `fyi` to david was shown once and is completed.
- [ ] **Step 2:** Run it; fix what it exposes in the owning task's code, test first.
- [ ] **Step 3:** `go clean -testcache && make test` passes twice.

### Task 6: Setup wording, skill, commands, dashboard, README, version

**Files:**
- Modify: `internal/setup/setup.go`, `internal/setup/setup_test.go`, `plugin/skills/handoff-protocol/SKILL.md`, `plugin/commands/start.md`, `plugin/commands/status.md`, `plugin/commands/send.md`, `internal/server/dashboard.html`, `README.md`, `plugin/.claude-plugin/plugin.json`, `plugin/tests/test_launcher.py` (only if it pins the version)

- Setup: with more than one other agent and no peer, the note becomes `other agents here: a, b. Your agent addresses them by name; -peer <name> only sets a default.` The summary's `peer:` line reads `peer:    none (3 agents: a, b, c)` in that case, and the "Next:" hint is shown only when there is no other agent at all.
- Skill (`handoff-protocol`): read it first and keep its structure and template. Add or rewrite, in plain imperative prose:
  - who is here (`handoff_peers`) and addressing by name; `to` may be left out only when answering;
  - before acting on a handoff in a task with more than two agents, read the task summary that came with it, and `handoff_thread` if the summary is not enough;
  - `answer` means "I changed and tested nothing": use it to answer a question, or to say the fault is not on your side before routing it on;
  - `response` means "I changed something" and sends everyone else back to verify; `verified` means "I tested the whole system against the latest changes and changed nothing"; never send `verified` without running the cross-system check;
  - the routing rule, verbatim in meaning: the agent that finds a failure decides who fixes it, and sends that agent a `request` in the same task naming the failing check, the evidence, and why that agent; an agent that believes the fault is elsewhere says so in a `response` and routes it on;
  - `fyi` for changes others should know about but need not act on; `to: "all"` when it concerns everyone; never use `fyi` for work;
  - closing, for the agent that opened the task: when your side passes, ask each agent that took part to verify the whole system; wait until none is unconfirmed; send `done`; if `done` is refused, do what the refusal says;
  - stop for a person, in addition to today's list: the same failure has been routed between agents twice; two agents disagree about whose system is at fault; the hop budget is nearly spent with failures still open.
- Commands: `start.md` plans across every agent involved (find them with `handoff_peers`), sends one `request` per agent that has work, and states the closing steps. `status.md` reports per task who it is waiting on and who has not confirmed. `send.md` says to name the recipient.
- Dashboard: each thread row shows participants, `waiting on` and `not confirmed` from the summary fields. No new controls. Check it by loading the page against a running server with a three-agent task and reading it.
- README: the opening no longer says two developers; the diagram caption and "How the hands-free loop works" describe a task among several agents; the kinds table gains `verified`, `answer` and `fyi`; "Safeguards" states the closing rule and that hops are per task (default 60); "Quick start" step 2 says a third repo joins the same way and that agents address each other by name; the HTTP table gains `thread`, `to: "all"`, `fyi=` and `summary`; remove the paragraph saying there is no published release yet. State plainly that every agent on a server can read every task.
- Version `0.4.0`.

- [ ] **Step 1:** Update `TestThirdRepoNeedsPeer` to the new note (`addresses them by name`) and add `TestPrintWithSeveralAgents` (`peer:    none (3 agents:`), see them fail.
- [ ] **Step 2:** Implement the setup wording; tests pass.
- [ ] **Step 3:** Write the skill, commands, dashboard and README changes; set the version.
- [ ] **Step 4:** `make test` passes; `make build && ./bin/handoff version` prints `handoff 0.4.0`. Run a three-agent flow by hand with the CLI in scratch directories and a scratch `HANDOFF_HOME` (setup three repos, a request, a response, a refused `done`, `verified`, `done`), read the output of `handoff threads` as a user would, load the dashboard once, then `handoff stop`.
