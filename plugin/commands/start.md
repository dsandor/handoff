---
description: Start a collaborative task with the peer agent and run on autopilot until it's done
argument-hint: <what needs to happen across both projects>
---

Start a cross-repo task with the peer agent: $ARGUMENTS

1. Use the handoff-protocol skill.
2. Work out what must change on **our** side and what the peer must change on theirs, including any contract change. If the task would break the contract for existing consumers and the user didn't say that's intended, ask the user before going further.
3. Do our part first if the peer depends on it (usually: update the contract, implement, test, commit on a branch).
4. Call `handoff_autopilot` with `enabled: true`.
5. Send one `handoff_send` with `kind: "request"` and no `reply_to`, using the template from the skill. Include the contract diff and the commit/branch refs.
6. End your turn. The Stop hook will deliver the peer's replies to you; work each one the same way. We opened this thread, so we close it: when the peer's `response` arrives, verify the result on our side, then send `kind: "done"`. Do not ask the user for confirmation between hops unless the skill's "When to stop" list applies.
