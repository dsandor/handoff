---
description: Stop the local handoff server on this machine (it starts again when needed)
allowed-tools: Bash("${CLAUDE_PLUGIN_ROOT}/bin/handoff" stop)
---

Run `"${CLAUDE_PLUGIN_ROOT}/bin/handoff" stop` exactly like that, with the path in double quotes, and show its output to the user as it is.

This stops the server that `/handoff:setup` started on this machine. Handoffs, tokens and each repo's settings are kept, and the server starts again by itself the next time a handoff command or tool needs it. If autopilot is on in a session, its next wait will start the server again; tell the user to run `/handoff:autopilot off` first if they want it to stay stopped.
