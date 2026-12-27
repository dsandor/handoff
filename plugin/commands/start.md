---
description: Start a task with the other agents and run on autopilot until it's done
argument-hint: <what needs to happen across the projects>
---

Start a cross-repo task with the other agents: $ARGUMENTS

1. Use the handoff-protocol skill.
2. Call `handoff_peers` to see who is here. Work out what must change on **our** side and what each other agent must change on theirs, including any contract change. If the task would break the contract for existing consumers and the user didn't say that's intended, ask the user before going further.
3. Do our part first if the others depend on it (usually: update the contract, implement, test, commit on a branch).
4. Call `handoff_autopilot` with `enabled: true`.
5. Open the task with one `handoff_send`: `kind: "request"`, the agent's name in `to`, no `reply_to`, using the template from the skill. Include the contract diff and the commit/branch refs. If other agents have work too, send each its own `request` with `thread` set to the task id from the first send.
6. End your turn. The Stop hook delivers replies to you; work each one the same way. We opened this task, so we close it, following "Closing a task" in the skill: when our side passes, ask each agent that took part to verify the whole system, wait until nobody is unconfirmed, then send `kind: "done"`. Do not ask the user for confirmation between hops unless the skill's "When to stop" list applies.
