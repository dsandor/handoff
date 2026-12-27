---
description: Write a handoff from the current work and send it to the peer agent
argument-hint: [what the peer needs to do]
---

Send a handoff to the peer agent. Extra direction from the user: $ARGUMENTS

Use the handoff-protocol skill. Base the handoff on what we've done in this session (look at `git diff`/`git log` for exact changes and SHAs). Choose the right `kind` (`request` for new work, or `reply_to` + `response`/`question` if we're answering a handoff). Show the user the title and a two-line summary after sending, not the whole body.
