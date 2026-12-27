---
description: Write a handoff from the current work and send it to another agent
argument-hint: [who it is for and what they need to do]
---

Send a handoff to another agent. Extra direction from the user: $ARGUMENTS

Use the handoff-protocol skill. Base the handoff on what we've done in this session (look at `git diff`/`git log` for exact changes and SHAs). Name the recipient in `to` (`handoff_peers` lists them); if the user did not say who and more than one other agent is here, ask. Choose the right `kind`: `request` for new work, or `reply_to` with `response`, `verified`, `answer` or `question` if we're answering a handoff; `fyi` if nothing is asked. Show the user the title and a two-line summary after sending, not the whole body.
