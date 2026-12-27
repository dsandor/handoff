# Diagrams

Five views of handoff. Each has a static image (`.svg`, shown below), an interactive page (`.html`: open it in a browser to click any box or arrow for detail, search, and switch theme), and its source (`src/*.json`).

They describe version 0.4.0 (shared tasks). They were written from the code by hand and are not pinned to source lines, so update them when the behaviour changes.

## 1. Architecture: how the pieces fit together

What runs on each developer's machine, what the server holds, and who talks to what.

![Architecture](architecture.svg)

Interactive: [architecture.html](architecture.html)

## 2. Sequence: one task, three agents

A break that crosses three systems, from the first request to the close. Shows who addresses whom, a `done` refused because work is outstanding, and the close reaching everyone.

![One task, three agents](task-sequence.svg)

Interactive: [task-sequence.html](task-sequence.html)

## 3. Data flow: how a handoff travels

One handoff from the sender's tool call to the recipient's next instruction: the checks it passes, where it is stored, and how it is delivered.

![How a handoff travels](handoff-dataflow.svg)

Interactive: [handoff-dataflow.html](handoff-dataflow.html)

## 4. Lifecycle: the states of a task

When a task is open, when it is waiting for agents to confirm, when `done` is accepted, and how a person or the hop limit ends it.

![Life of a task](task-lifecycle.svg)

Interactive: [task-lifecycle.html](task-lifecycle.html)

## 5. Workflow: what `/handoff:setup` does

The steps behind the one setup command, the files it writes, and the two ways it stops.

![What /handoff:setup does](setup-workflow.svg)

Interactive: [setup-workflow.html](setup-workflow.html)

## Regenerating

The diagrams are made with [Archify](https://github.com/tt-a1i/archify) (needs Node 18+ and Chrome). From a checkout of that repo:

```bash
cd archify
node bin/archify.mjs finalize architecture /path/to/handoff/docs/diagrams/src/architecture.json out/architecture.html --quality showcase
node bin/export-svg.mjs out/architecture.html out/architecture.svg auto
```

Use the matching type for each source: `architecture`, `sequence` (task-sequence), `dataflow` (handoff-dataflow), `lifecycle` (task-lifecycle), `workflow` (setup-workflow).
