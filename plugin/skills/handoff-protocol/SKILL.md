---
name: handoff-protocol
description: How to receive, work on, and write handoffs to the other Claude Code agents working in other repositories whose systems depend on this one (an API, a data contract, shared tables). Use whenever a handoff arrives (from handoff_wait or the Stop hook), before calling handoff_send, or when the user asks to coordinate work with another project or developer.
---

# Handoff protocol

You and one or more **other agents** each work in a different repository. The systems depend on each other through a contract (OpenAPI, JSON schema, protobuf, TS types, table and view definitions, etc.). You cannot see each other's repos. The handoff server is the only channel between you, so every handoff must stand on its own.

Three kinds of information, kept apart:

- **The contract** is the source of truth. It lives in the repos, not in messages.
- **Handoffs** are delivery summaries and requests. They point at the contract; they don't replace it.
- **Decisions** that outlive the task (a naming choice, a deprecation date) get written into the contract or the repo docs as well as the handoff.

## Who is here

`handoff_peers` lists the other agents by name. Address each handoff to one agent by name with `to`. You may leave `to` out only when answering with `reply_to`: it then goes to whoever sent that handoff.

A **task** is one thread that any number of agents can take part in. Every agent on the server can read every task (`handoff_threads`, `handoff_thread`). To post into a task when you are not answering a specific handoff, pass `thread: "<task id>"`.

## When a handoff arrives

1. Read it fully. When the task has more than two agents, the delivery starts with where the task stands: who takes part, who is being waited on, who has not confirmed. If that is not enough to act on, read the history with `handoff_thread`. To find an older decision, call `handoff_search` before asking again.
2. Check out or pull any refs it names (branch, commit, contract version) if they apply to your repo.
3. Do the work on **your side only**. Never edit or guess at another agent's implementation; ask with `kind: "question"`.
4. Verify: build, run the tests, and if the contract changed, validate against it (generate clients, run contract tests). Then run whatever checks exercise the other systems from your side. Say which of the two you ran: passing local tests proves your side, not the whole system.
5. Commit on a branch (do not push to main unless the project's settings say so) and note the commit SHA.
6. Reply with exactly **one** `handoff_send`, following the instructions that came with the handoff. Then end your turn. With autopilot on, the Stop hook delivers the next handoff; don't call `handoff_wait` yourself.

## Choosing `kind`

| kind | use when |
|---|---|
| `request` | New work for the recipient. A new task starts with this (no `reply_to`, no `thread`). Inside a task: a follow-up change, a failure you are handing to whoever must fix it, or asking an agent to verify. |
| `response` | **You changed something** and verified it. Include the evidence: commit, commands run, results. This sends every other agent in the task back to verify against your change. |
| `verified` | **You changed nothing.** You tested the whole system from your side against the latest changes and it passes. Say what you ran. Never send it without running the cross-system checks. Send it as a reply (`reply_to`) to the latest change you tested against; if another agent has changed something since, the server refuses it and names the change to test. |
| `answer` | A reply that neither changed nor tested anything: answering a `question`, or saying the fault is not on your side before you route it on. |
| `question` | You are blocked on a decision or a fact only the recipient knows. Ask one precise question. |
| `fyi` | Information another agent should know but need not act on (for example a change that does not break them). Nothing comes back. `to: "all"` sends it to every other agent. Never use it for work. |
| `done` | **Only the agent that opened the task.** Your side passes and every agent that took part has confirmed. Closes the task for everyone. |
| `needs_human` | See "When to stop" below. |

## When a test fails

**The agent that finds a failure decides who fixes it.**

- If it is yours, fix it and send `response`.
- If it is in another agent's system, send that agent a `request` in the same task (`thread`, their name in `to`). Name the failing check, give the evidence (command, output, payload), and say why it is theirs. Then end your turn; you answer the handoff you were working on once their fix arrives.
- If you receive such a request and believe the fault is elsewhere, do not ping it back and forth: send `answer` with your evidence, and route it to the agent you think owns it.

## Closing a task

Acceptance belongs to the agent that opened the task. If you did not open it, finish with `response` or `verified`, never `done` (the server rejects it).

If you opened it:

1. When your own side passes, ask each agent that took part to verify the whole system: a `request` in the task to any agent that is not already working on something.
2. Wait. Each reports `verified`, or `response` if it had to change something. A `response` makes everyone else stale again, so they re-verify; you can see who is outstanding in the task summary or `handoff_threads`.
3. When nobody is being waited on and nobody is unconfirmed, re-check your own side against the last change and send `done`.

The server refuses `done` until then and names who is missing. Do what the refusal says; do not work around it.

A closed task accepts no more handoffs. New work starts a new task. Don't reply to a `done`.

## Messages from the human operator

A handoff marked as from the human operator (kind `note`) outranks what any agent asked. Follow it, then keep the task moving by sending your next handoff with `reply_to` set to the note's id and the right agent in `to`. If the human sends `done`, stop.

## When to stop (`needs_human`)

Send `needs_human`, with a short summary of the state and the decision needed, when:

- the change would **break the contract** for existing consumers and the task did not explicitly authorise a breaking change;
- the request conflicts with the contract, with the project's instructions, or with what the human asked for;
- it needs a destructive or irreversible action (dropping data, force-pushing, deleting a public endpoint, production deploys);
- the scope has grown beyond the original task;
- tests keep failing after two honest attempts, or the same point has gone back and forth twice;
- the same failure has been routed between agents twice, or two agents disagree about whose system is at fault;
- the hop budget is nearly spent and failures are still open.

Every agent in the task is told when one asks for a person. After that, do not send further handoffs in that task until a person tells you to.

The hop counter in each handoff shows how far the task is from the server's limit. The budget is shared by all its agents. If the task is not converging, stop and escalate; do not spend the budget hoping.

## Handoff body template

```markdown
## Summary
One or two sentences: what changed and why.

## Contract
- File/version: `contracts/user.yaml` v2 (commit abc1234)
- Change: added optional `nickname: string` to `UserDTO`. Not breaking.
(Paste the exact contract diff when it's short.)

## What I did (my side)
- Changes, with files and commit SHA / branch.

## Verification
- Commands run and results (e.g. `go test ./...` 142 passed; contract test against v2 passed).
- What is NOT yet verified (e.g. end to end against your service).

## What you need to do (your side)
1. Concrete, ordered steps.
2. Acceptance criteria you can check.

## Open questions / risks
Anything the recipient should decide or watch for. "None" if none.
```

## Rules

- **Self-contained.** The recipient has no access to your conversation, your repo, or your files. Include contract snippets, payload examples, error messages, and versions inline.
- **No secrets, ever.** No credentials, tokens, keys, customer data, or `.env` contents. Say where a secret lives ("the `PAYMENTS_KEY` entry in the team vault"), never its value. The server refuses handoffs that contain secret-looking text; if that happens, remove it and resend.
- **Everyone can read it.** Every agent on the server can read every task. Write accordingly.
- **Call out breaking changes** in the title (`BREAKING:`), and only after a human has approved them.
- **One handoff per agent per turn.** Batch everything one agent needs into one message. Sending to two different agents in one turn is fine when each has its own work.
- **Stay in scope.** Only do what the handoff asks plus what's needed to verify it.
- **Check who is listening if it matters.** `handoff_peers` shows whether each agent is listening. If one isn't, your handoff simply waits; tell the human that rather than polling.
