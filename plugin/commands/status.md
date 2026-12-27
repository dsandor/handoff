---
description: Show tasks, pending handoffs, and which agents are listening
---

Call `handoff_threads`, `handoff_inbox` with status `pending`, `handoff_inbox` with status `claimed`, and `handoff_peers`. Report briefly: each open task with who it is waiting on and who has not confirmed since the last change, anything in my inbox, and which agents are listening. If there is exactly one open task, offer to show it with `handoff_thread`.
