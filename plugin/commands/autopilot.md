---
description: Turn the hands-free handoff loop on or off for this project
argument-hint: on | off
---

The user said: "$ARGUMENTS" (treat empty as "on").

Call `handoff_autopilot` with `enabled` true for "on" or false for "off".

If it's now on: call `handoff_inbox`. If anything is pending, call `handoff_wait` with `timeout_seconds: 1` and work on it per the handoff-protocol skill, then reply and end your turn. If nothing is pending, tell the user in one line that this session will pick up handoffs automatically whenever it finishes a turn, and end your turn (the Stop hook takes over from there).
