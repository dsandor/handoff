---
description: Wait for the next handoff from the peer agent and work on it
argument-hint: [timeout seconds, default 300]
---

Call `handoff_wait` with `timeout_seconds` set to "$ARGUMENTS" if it is a number, otherwise 300. If a handoff arrives, follow the handoff-protocol skill: do the work on our side, verify it, and reply with one `handoff_send` using `reply_to`. If nothing arrives, say so in one line and stop.
