# Shared tasks: more than two agents

Date: 2026-12-27
Status: awaiting approval

This is the first of three pieces agreed with the owner, in this order:

1. Shared tasks (this document).
2. A named project with a shared join code.
3. Slack as a window for people (mirror, pings, replies as notes).

Pieces 2 and 3 get their own designs.

## Intent

handoff was built for two developers. The owner wants three or more to use it.
The scenario he gave:

- Matt curates data in Snowflake. Ramesh builds a coverage manager on that
  data. David builds a portfolio ranking tool on Matt's data and on the
  coverage manager.
- A change or a break in one system usually touches at least two others.
- All three need to exchange status, issues and changes. Their agents fix
  what is broken or needs improving.
- The work is a loop: implement, test locally, report, test the whole system
  together, repeat until the whole system works.
- Agents address handoffs to each other by name.
- When a full-system test fails, **whichever agent found the failure decides
  who should fix it.**

## Goals

- Any agent on the server can send a handoff to any other, by name, inside
  the same task.
- Every agent can read every task, including handoffs not addressed to it.
- A task is finished only when every agent that took part has confirmed the
  whole system works on its side, against the latest changes.
- An agent can tell the others about a change without asking them to do
  anything.
- Three or more agents on autopilot cannot keep each other busy forever.
- Two-agent use keeps working exactly as it does today.

## Non-goals

- Project names and join codes (piece 2). Until then, one server is one
  group and everyone on it sees everything.
- Slack (piece 3).
- Sending one piece of work to several agents at once. Each request has one
  owner.
- Private tasks, roles, or per-task membership lists.
- Deciding who is "responsible" for a system. Agents address each other by
  name; the tool does not know who owns Snowflake.

## Anti-goals

- A task that reports done while one agent's confirmation predates a later
  change by another.
- Agents woken for things that need nothing from them.
- A failure that nobody is assigned to: every failure report names who fixes
  it.
- Breaking the guarantees that exist today: identity from tokens, the secret
  guard, the human's note and stop, closed means closed.

## How it works today (what changes)

From `internal/store/store.go`:

- A handoff goes from one agent to one agent. **Kept.**
- A reply must come from one of the two agents on the handoff it answers
  (`Create`, the `not a participant` check). **Changes:** any agent may
  post into any open task.
- An agent sees only handoffs it sent or received (`canSee`). **Changes:**
  every agent sees every task.
- Hops count along one chain of replies (`parent.Hop + 1`). **Changes:**
  the budget is counted across the whole task.
- Only the agent that opened a thread can send `done`, at any time.
  **Changes:** it still is the opener, but `done` is refused until the
  others have confirmed.
- Each repo has one `peer` (`internal/config`), and setup pairs two repos
  automatically. **Changes:** `peer` becomes an optional default.

"Thread" and "task" are the same thing. The code and the HTTP API keep the
word thread; the docs and the agent-facing text say task where it reads
better.

## Approaches

**A. Shared tasks.** Chosen. A task belongs to the whole group. Each handoff
still goes to one named agent, so delivery, claiming and replying are
unchanged; what changes is who may post, who may read, and when a task may
close. Most change to the store's rules, in exchange for a real notion of
"the whole system works".

**B. Two-party threads, linked.** A task would be a set of linked two-agent
threads plus a feed. Less change, but nothing represents the whole system
passing: each pair signs off separately. Rejected because it works against
the cross-system testing the owner described.

**C. A status feed plus two-party handoffs.** Simplest, but every agent is
woken by everything and there is still no shared notion of done. Rejected.

Dropped early: one handoff to several agents. It breaks claim-and-reply and
blurs who must answer.

## Design

Everything here is the builder's to refine unless marked **Decided** (the
owner chose it) or **My call** (the designer chose it; the owner may
reverse it).

### Posting into a task

**Decided:** each handoff has one sender and one recipient, and any agent
can address any other.

A handoff joins an existing task in one of two ways:

- `reply_to: <handoff id>`, as today. If the sender is that handoff's
  recipient, the handoff is marked completed, as today.
- `thread: <task id>`, new. For an agent that was not part of the exchange
  it is reacting to: Ramesh's agent reads that Matt's agent changed a
  table, finds its own tests failing, and sends Matt's agent a request in
  the same task.

Any agent may use either on any open task. A closed task still refuses new
handoffs.

### Reading

**Decided:** every agent can read every task.

`GET /v1/threads`, `GET /v1/threads/{id}`, `GET /v1/handoffs/{id}` and
`GET /v1/search` stop filtering by sender and recipient. The inbox does not
change: it is still only what is addressed to you.

**My call:** this applies to every agent on the server, with no switch to
turn it off. A server shared by unrelated pairs would lose its privacy;
piece 2 (projects) is where separation belongs.

### Kinds

Two new kinds join `request`, `response`, `question`, `done`, `needs_human`
and `note`.

| Kind | Meaning | Reply expected | Counts as a hop |
|---|---|---|---|
| `verified` | I tested the whole system against the latest changes and it passes on my side. I changed nothing. | no | yes |
| `fyi` | Something you should know. Nothing is asked of you. | no | no |

`response` keeps its meaning and gains a consequence: it says "I did or
changed something", so it makes everyone else's earlier confirmation stale.

`fyi` may be addressed to `all`, which the server turns into one `fyi` per
other agent. `all` is refused for every other kind.

### Who takes part

An agent takes part in a task once it has sent a `request`, `response`,
`question` or `verified` in it, or has been sent a `request` or `question`
in it. Receiving an `fyi` does not make an agent take part. The human never
counts.

### Routing a failure

**Decided:** the agent that finds a failure decides who fixes it.

There is no new mechanism for this: the agent sends a `request` to the
agent it picks, in the same task, with the failure evidence. The
handoff-protocol skill states the rule and requires the request to name the
failing check and why that agent was chosen. An agent that receives such a
request and believes the fault lies elsewhere answers with a `response`
saying so and sends its own `request` to whoever it thinks should fix it.
If two agents send the same failure back and forth, that is the "repeated
failure" case the skill already escalates with `needs_human`.

### When a task may close

**Decided:** every agent that took part must confirm the whole system
works; the agent that opened the task sends the final `done`.

**My call**, the exact rule. The opener's `done` is accepted only when both
hold:

1. No `request` or `question` in the task is still pending or claimed.
2. Every other agent taking part is *current*: its latest `response` or
   `verified` in the task is not older than the latest `response` by anyone
   in the task.

When `done` is refused, the error names the agents that are not current and
any handoffs still open, so the opener's agent knows whom to ask.

Why this rule:

- With two agents it reduces to today's behaviour. B's `response` is the
  latest response, so B is current and A may close.
- With three: Matt's agent fixes a table and sends a `response`. Ramesh's
  and David's agents must each send `verified` (or a `response` of their
  own) after it. If Ramesh's agent then changes something and sends a
  `response`, Matt's and David's confirmations are stale again and both must
  re-verify. That is the "test, report, test the whole system again" loop.
- A `request` asking someone to re-verify does not make anyone stale; only
  a reported change does.

The human can still close any task at once, as today.

When a task closes or goes to `needs_human`, every agent taking part must
learn of it so its autopilot stops. The `done` or `needs_human` handoff is
addressed to one agent; the server adds a notice for each of the others.

### Hop budget

**My call:** a task's hop count is the number of handoffs in it, not
counting the human's notes or `fyi`. `-max-hops` is the budget for the
whole task, and its default rises from 30 to 60, because one budget is now
shared by three or more agents. Past the limit only `done` and
`needs_human` are accepted, as today.

### What an agent is told

- **Addressed to it** (`request`, `question`, `response`, `verified`): as
  today, through the Stop hook when autopilot is on, the SessionStart hook,
  and `handoff_wait`.
- **`fyi`:** it must not wake an idle agent or keep one from stopping. It is
  shown the next time the agent receives a handoff or starts a session, and
  it is then marked completed without a reply.
- **Receiving a handoff** now includes a short summary of the task around
  it: who takes part, who is waiting on whom, and who is current. An agent
  joining a task late needs this to act sensibly without reading the whole
  thread first.

### Client side

- `handoff_send` gains `thread`. `to` is required unless it can be
  inferred: from `reply_to` (the other agent on that handoff), or from the
  repo's default peer. With neither, the tool answers with the list of
  agents and asks for `to`.
- `handoff_send` accepts the new kinds, and `to: "all"` for `fyi`.
- `handoff_threads` and `handoff_thread` cover every task. The summary adds
  who it is waiting on and who is current.
- `handoff_peers` already lists every agent.
- `handoff send` on the command line gains `-thread`.
- `peer` in `.handoff/config.json` stays as an optional default. Setup
  stops treating "more than one other agent" as something to fix: it lists
  the agents and says the agent will address them by name. Auto-pairing of
  exactly two local repos stays.

### The skill and the commands

`plugin/skills/handoff-protocol/SKILL.md` is the agent's rulebook and needs
the most careful writing. It must cover:

- addressing by name, and how to find out who is there;
- reading the task before acting on a handoff that joins one;
- `response` versus `verified`, and that a `response` sends everyone back to
  re-verify;
- the routing rule for failures;
- when to send an `fyi`, and to `all`;
- how the opener closes: ask each agent to verify the whole system, wait for
  them to be current, then `done`; what to do when `done` is refused;
- the existing escalation list, plus "the same failure is being passed
  between agents".

`/handoff:start` plans across every agent involved, not one peer.
`/handoff:status` reports per task who it is waiting on and who is current.

### Dashboard

Each task shows the agents taking part, who it is waiting on, and who is
current. No new controls.

### Stored data

All changes add to what is stored. An existing `handoffs.json` loads
unchanged, and its threads behave as two-agent tasks.

## Testing

- Store rules, as unit tests: a third agent posts into a task with
  `thread`; a closed task refuses it; everyone can read; the inbox is
  unchanged; `all` only for `fyi`; `fyi` does not add a hop or a
  participant; the hop count spans the task.
- The closing rule, case by case: two agents as today; three agents with
  one not current; a later `response` making earlier confirmations stale; a
  re-verify `request` not making anyone stale; an open request blocking
  `done`; the error naming who is missing; the human closing regardless.
- Notices to the other agents on `done` and `needs_human`.
- A three-agent loop through MCP and the Stop hooks, in the style of the
  existing two-agent test: a change, a failure found by a third agent and
  routed by it, a fix, re-verification by all, and the close.
- `fyi` does not wake a waiting Stop hook, and is delivered with the next
  handoff.
- The existing two-agent tests pass unchanged, apart from the default hop
  limit.

## Added after review

All four are the designer's calls.

- **A third new kind, `answer`.** It is for replying without having changed
  or tested anything: answering a `question`, or saying "the fault is not on
  my side" before routing a failure on. It counts as a hop and as taking
  part, but it neither makes anyone stale nor makes its sender current.
  `response` is then strictly "I changed something", and `verified` strictly
  "I tested the whole system and changed nothing".
- **`needs_human` with three agents.** Every agent taking part gets the
  notice and its autopilot stops. Agents are not blocked from posting
  afterwards, so a person can resume by telling their own agent to carry on,
  as today. The task keeps a "a person was asked for" mark until the human
  posts a note or closes it, so the dashboard does not lose the flag when a
  third agent that was mid-work reports in.
- **A standalone `fyi`.** An `fyi` may start a thread of its own. `fyi` to
  `all` creates one thread, not one per recipient. Such a thread has status
  `info`: it is not open work, cannot be closed and needs no closing. If
  someone later posts a `request` into it, it becomes an open task whose
  opener is the sender of that first request.
- **Autopilot across several tasks.** Autopilot is one switch per repo. A
  `done` (notice or not) turns it off only if the agent takes part in no
  other open task. A `needs_human` always turns it off.

## Left to the builder

- Field names for the new summary information.
- How the notices on close are stored and shown.
- How `fyi` delivery is batched and worded.
- Whether "current" is computed on demand or stored.
- Wording of errors and of the skill.
