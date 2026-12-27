---
name: setup
description: Set up handoff for this project so it can send and receive handoffs. Starts a local server on this machine by default, pairs with another local repo automatically, or joins a coworker's server from an invite. Use when the user runs /handoff:setup, asks to set up or connect handoff, pastes a line starting with "handoff1.", or a handoff tool says the project is not set up.
argument-hint: "[invite-line | invite <name> -url <address> | -status]"
allowed-tools: Bash("${CLAUDE_PLUGIN_ROOT}/bin/handoff" setup *)
---

Set up handoff for this project. The user's arguments: $ARGUMENTS

Everything is done by one command. Run it exactly in this form, with the path in double quotes, and add only the arguments described below:

- **No arguments**: `"${CLAUDE_PLUGIN_ROOT}/bin/handoff" setup -agent claude`
- **The arguments contain a word starting with `handoff1.`** (an invite, possibly pasted with `/handoff:setup` in front): `"${CLAUDE_PLUGIN_ROOT}/bin/handoff" setup -agent claude <that word>`
- **The arguments start with `invite`**: `"${CLAUDE_PLUGIN_ROOT}/bin/handoff" invite <the rest of the arguments>` (this one asks the user for permission each time, on purpose: it hands out a token and, with `-url`, opens the server to other machines)
- **`-status`, `-name <n>` or `-peer <p>`**: pass them through after `setup -agent claude`.

Then:

1. Show the command's output to the user as it is. It is short and written for them. Do not add tokens or file contents to it, and do not open `.handoff/config.json` or the tokens file.
2. If the command failed, show its message and stop. It says what to do. Do not try to fix things by editing settings files or starting a server yourself.
3. If it printed an invite line, tell the user to send that whole line to their coworker over a private channel, because it contains the coworker's token.
4. If setup succeeded, call `handoff_peers` to confirm the tools work. If the handoff tools are not available in this session, tell the user to run `/mcp`, reconnect `handoff`, and try again.
5. If the output says `peer: none yet`, repeat its "Next:" lines. Otherwise tell the user they can start with `/handoff:start <task>`, or run `/handoff:autopilot on` in the session that should receive work.

Opening the local server to other machines happens only when the user passes `-url` to `invite`. Never add `-url` yourself; if the invite command says the server only listens on this machine, relay that and ask the user what address their coworker can reach.
