---
name: handoff-protocol
description: How to receive, work on, and write handoffs to a peer Claude Code agent working in another repository that shares an API contract with this one. Use whenever a handoff arrives (from handoff_wait or the Stop hook), before calling handoff_send, or when the user asks to coordinate work with the other project or developer.
---

# Handoff protocol

You and a **peer agent** work in two different repositories that talk through an API and a shared contract (OpenAPI, JSON schema, protobuf, TS types, etc.). You cannot see each other's repos. The handoff server is the only channel between you, so every handoff must stand on its own.

Three kinds of information, kept apart:

- **The contract** is the source of truth. It lives in the repos, not in messages.
- **Handoffs** are delivery summaries and requests. They point at the contract; they don't replace it.
- **Decisions** that outlive the thread (a naming choice, a deprecation date) get written into the contract or the repo docs as well as the handoff.

## When a handoff arrives

1. Read it fully. For earlier context call `handoff_thread`; to find an older decision call `handoff_search` before asking the peer again.
2. Check out or pull any refs it names (branch, commit, contract version) if they apply to your repo.
3. Do the work on **your side only**. Never edit or guess at the peer's implementation; ask with `kind: "question"`.
4. Verify: build, run the tests, and if the contract changed, validate against it (generate clients, run contract tests). Passing local tests proves your side, not the integration, so say which one you checked.
5. Commit on a branch (do not push to main unless the project's settings say so) and note the commit SHA.
6. Reply with exactly **one** `handoff_send` using `reply_to` = the id you received. Then end your turn. With autopilot on, the Stop hook delivers the next handoff; don't call `handoff_wait` yourself.

## Choosing `kind`

| kind | who | use when |
|---|---|---|
| `request` | either | Starting new work for the peer (no `reply_to`; every new thread starts with this), or asking for a follow-up change inside a thread. |
| `response` | either | Your side of what was asked is done and verified. Include the evidence: commit, commands run, results. |
| `question` | either | You are blocked on a decision or a fact only the peer side knows. Ask one precise question. |
| `done` | **only the agent that opened the thread** | You have the peer's `response`, and you have verified the result in your own repo. Closes the thread for both agents. |
| `needs_human` | either | See "When to stop" below. |

**Acceptance belongs to the requester.** The side that asked for the work is the one that signs it off. If you did not open the thread, finish with `response`, never `done` (the server rejects it). If you opened it, don't send `done` on the peer's word alone: pull their change or hit their endpoint and check it first.

A closed thread accepts no more handoffs. New work starts a new thread. Don't reply to a `done`.

## Messages from the human operator

A handoff marked as from the human operator (kind `note`) outranks what the peer agent asked. Follow it, then keep the thread moving by sending your next handoff to the peer with `reply_to` set to the note's id. If the human sends `done`, stop.

## When to stop (`needs_human`)

Send `needs_human`, with a short summary of the state and the decision needed, when:

- the change would **break the contract** for existing consumers and the task did not explicitly authorise a breaking change;
- the request conflicts with the contract, with the project's instructions, or with what the human asked for;
- it needs a destructive or irreversible action (dropping data, force-pushing, deleting a public endpoint, production deploys);
- the scope has grown beyond the original task;
- tests keep failing after two honest attempts, or you and the peer have gone back and forth on the same point twice.

The hop counter in each handoff shows how far the thread is from the server's limit. If you are past ~6 hops without converging, stop and escalate.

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
2. Acceptance criteria the peer can check.

## Open questions / risks
Anything the peer should decide or watch for. "None" if none.
```

## Rules

- **Self-contained.** The peer has no access to your conversation, your repo, or your files. Include contract snippets, payload examples, error messages, and versions inline.
- **No secrets, ever.** No credentials, tokens, keys, customer data, or `.env` contents. Say where a secret lives ("the `PAYMENTS_KEY` entry in the team vault"), never its value. The server refuses handoffs that contain secret-looking text; if that happens, remove it and resend.
- **Call out breaking changes** in the title (`BREAKING:`), and only after a human has approved them.
- **One handoff per turn.** Batch everything the peer needs into one message.
- **Stay in scope.** Only do what the handoff asks plus what's needed to verify it.
- **Check the peer if it matters.** `handoff_peers` shows whether the other agent is listening. If it isn't, your handoff simply waits; tell the human that rather than polling.
