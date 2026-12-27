# One-command setup for handoff

Date: 2026-12-27
Status: awaiting approval

## Intent

Getting handoff working today takes too many manual steps: install the binary,
fix `PATH`, generate tokens, write a token file, start a server and keep its
terminal open, write `.claude/settings.local.json` in each repo, add
permissions, restart the session. The owner wants to type one command inside
an AI agent such as Claude Code and have it set up whatever is needed.

## Goals

- In a repo with the plugin installed, `/handoff:setup` leaves that repo ready
  to send and receive handoffs, with no other manual step.
- Local by default: both agents on one machine, server included. Running
  `/handoff:setup` in a second repo on the same machine connects the two.
- A remote peer can be added later with a one-line invite.
- No session restart after setup in the normal case.
- Nobody edits `PATH` or a shell profile.
- The setup logic lives in the binary, so it behaves the same every run, is
  covered by tests, and works from any agent that can run a command.

## Non-goals

- Windows support.
- TLS. The server still speaks plain HTTP; the README advice (private network,
  mesh VPN, or a proxy) stands.
- Running the server as a system service (launchd, systemd).
- Automatic pairing when more than two agents share a server.
- Plugin packaging for agents other than Claude Code. The binary works from
  them; only the Claude Code plugin ships.

## Anti-goals

These would make the feature a failure even if it works:

- Opening the server to the network without the user asking for it.
- Granting permissions beyond handoff's own tools.
- Writing a token anywhere git would pick it up.
- A hook that slows down or breaks sessions in a repo that was never set up.

## Constraints

- A slash command only exists once the plugin is installed, so the floor is
  two steps: install the plugin, then `/handoff:setup`.
- The plugin currently calls a bare `handoff` on `PATH`
  (`plugin/.mcp.json`, `plugin/hooks/hooks.json`).
- Settings currently come only from `HANDOFF_URL`, `HANDOFF_TOKEN` and
  `HANDOFF_PEER` (`internal/client/client.go` `FromEnv`,
  `internal/mcp/mcp.go` `New`). The MCP server reads them once at start.
- `handoff serve` reads its token file once at start and refuses to start
  with fewer than two agents (`cmd/handoff/main.go` `serve`).
- The project uses the Go standard library only. Keep it that way.
- The owner's rule for scripts is Python first, then zsh.
- Fetching a prebuilt binary needs the repo published on GitHub with tagged
  releases. This checkout is not yet a git repo, so until it is published the
  launcher relies on a locally built binary.

## Approaches

**A. The binary does the setup; the slash command is a thin wrapper.** Chosen.
New subcommands hold all the logic. The plugin carries a launcher that finds
or fetches the binary. Most Go code of the options, but deterministic,
testable, and usable from any agent.

**B. The agent does the setup from written instructions, no Go changes.**
Quick to write, but every step asks for permission, results vary between
runs, it only works in Claude Code, and a restart is still needed. Rejected
because it works against the reason for the request.

**C. A `curl | sh` installer run outside the agent.** Rejected: it is not a
command in the agent.

The owner picked A, and picked "local by default, with an invite for a remote
peer" over local-only or remote-only.

## Design

Everything below is the builder's call to refine unless marked **Decided**.

### What the user sees

First repo:

```
> /handoff:setup
handoff is set up for this repo.
  agent:   api-service
  server:  http://127.0.0.1:8791 (local, starts itself when needed)
  peer:    none yet
Next: run /handoff:setup in the other repo on this machine,
or run /handoff:setup invite <name> to connect a coworker.
```

Second repo on the same machine:

```
> /handoff:setup
handoff is set up for this repo.
  agent:   web-app
  server:  http://127.0.0.1:8791 (local)
  peer:    api-service (paired; api-service now points at web-app)
```

Remote peer:

```
> /handoff:setup invite web -url http://100.64.0.7:8791
Send this line to your coworker. It contains their token; treat it as a secret.
  /handoff:setup handoff1.eyJ1cmwiOi...
```

The coworker pastes that line into their agent.

### Commands (Decided: these three shapes)

- `handoff setup [-name N] [-peer P]`: set up this repo against the local
  server on this machine, creating that server's state on first use.
- `handoff setup <invite>`: set up this repo from an invite.
- `handoff invite <name> [-url U]`: add an agent and print its invite.

Running `handoff setup` again in a repo that is already set up changes
nothing: it checks the connection, restarts a local server that is down, and
prints the same summary. It never regenerates a token.

`handoff setup -status` prints the summary without changing anything.

### Settings file (Decided: the binary reads a file as well as the environment)

Per repo: `<project>/.handoff/config.json`, mode `0600`:

```json
{ "url": "http://127.0.0.1:8791", "token": "…", "name": "api-service",
  "peer": "web-app", "local": true }
```

`.handoff/` is already ignored by the repo's `.gitignore`, and setup writes
`.handoff/.gitignore` containing `*` (as `SetAutopilot` does today) so the
token stays out of git in other repos too.

Lookup order for each of URL, token and peer: environment variable first,
then the file. Existing environment-only setups and tests keep working.

The project directory comes from `format.ProjectDir()`; hooks use the `cwd`
they are given. If no config is in that directory, look in parent directories
up to the filesystem root.

The MCP server must resolve settings on each tool call instead of once at
start, so a session that started before setup works after it. With no
settings, a tool returns "not set up; run /handoff:setup".

### Local server (Decided: starts itself, no terminal to keep open)

Machine-wide state lives in one directory, `HANDOFF_HOME` if set, otherwise
`handoff/` under `os.UserConfigDir()`:

```
tokens.txt      name=token per line, 0600
handoffs.json   thread data, 0600
server.json     listen address and port
agents.json     agent name -> project directory, for pairing
server.log
bin/            binaries fetched by the launcher
```

First `handoff setup` on a machine: pick a free port, starting at 8787 and
moving up if taken (8787 is taken on the owner's machine), bind to
`127.0.0.1`, create a `human` token and this repo's token, and start the
server detached with its output going to `server.log`.

Starting on demand: when a config has `"local": true` and the health check
fails, any command that needs the server starts it and waits briefly for it
to answer. If two sessions race, the loser fails to bind and exits; both then
see a healthy server. Hooks may start the server too, but must stay inside
their time limits.

Two server changes are needed:

- Drop the "at least two agents" check, since the first setup has one.
- Pick up new entries in the token file without a restart. Suggested: on an
  unknown token, re-read the file if its modification time changed.

### Naming and pairing

The agent name defaults to the repo directory name, lower-cased with anything
outside `[a-z0-9-]` turned into `-`. `-name` overrides it. `human` is refused.
A name already used by a different project directory is refused with a
suggestion to pass `-name`.

When the second local repo is set up and exactly one other agent exists, the
two are paired: the new repo's `peer` is set to the first, and the first
repo's `config.json` (found through `agents.json`) gets its `peer` set to the
new one if it has none. With more than one other agent, nothing is paired
automatically; setup lists the names and asks for `-peer`.

### Invites

`handoff invite <name>` must run where the token file is, because it appends
`name=token` to it. It prints one line:

```
handoff1.<base64url of {"url","token","name","peer"}>
```

`peer` is the inviter's own agent name. If the inviter's repo has no peer
yet, it is set to `<name>`.

`handoff setup <invite>` decodes it, writes this repo's `config.json` with
`"local": false`, and checks the connection with `/v1/whoami`. A malformed
invite or a failed check leaves nothing written.

Reaching the server from another machine: a local server listens only on
`127.0.0.1`. `handoff invite` without `-url` therefore refuses for a
loopback-only server and explains why. With `-url`, it records the address,
restarts the local server listening on all interfaces, prints a one-line
warning that traffic is plain HTTP, and puts that URL in the invite. This is
the only path that opens the server to the network, and it happens only when
the user passes `-url`.

For a server the user runs themselves (Docker, another host),
`handoff invite <name> -tokens-file F -url U` does the same against that
token file and starts nothing.

The invite carries a token and will appear in the agent conversation on both
sides. That is accepted: tokens are per agent and are rotated by editing the
token file.

### Launcher (Decided: the plugin finds or fetches the binary)

`plugin/bin/handoff` is a small Python 3 script, following the owner's
scripting rule. `plugin/.mcp.json`, `plugin/hooks/hooks.json` and the slash
command call `${CLAUDE_PLUGIN_ROOT}/bin/handoff` instead of bare `handoff`.

It looks for a binary in this order and then replaces itself with it
(`os.execv`), passing all arguments through:

1. `HANDOFF_BIN`
2. `<state dir>/bin/handoff-<plugin version>`
3. `handoff` on `PATH`
4. `$(go env GOPATH)/bin/handoff`, falling back to `~/go/bin/handoff`

If none exists:

- For `setup` and `mcp`: download the release asset for this OS and
  architecture at the plugin's version, check it against the release's
  SHA-256 checksum file, and store it at (2). If the download fails and `go`
  is available, run `go install …/cmd/handoff@v<version>` with `GOBIN`
  pointing at the state `bin/` directory. If both fail, print one clear
  message saying what to do.
- For `hook`: exit 0 silently. A hook never downloads anything.

A binary whose checksum does not match is deleted and never run.

Trade-off recorded: a POSIX shell launcher would run on machines without
Python 3. Python was chosen because of the owner's rule.

### Release builds

A GitHub Actions workflow builds on a `v*` tag for macOS and Linux, amd64 and
arm64, and publishes the binaries with a `checksums.txt`. The binary's
version string comes from the build instead of the literal in `main.go`, and
matches `plugin/.claude-plugin/plugin.json`.

### Slash command

`plugin/commands/setup.md`, with an argument hint of
`[invite | invite <name> -url <address>]`. It runs the launcher with
`setup` or `invite` and the user's arguments, shows the binary's summary as
is, then calls `handoff_peers` to confirm the tools work. If the tools are
missing because the MCP server could not start earlier, it tells the user to
reconnect it with `/mcp`.

### Permissions

When run for Claude Code (the slash command passes `-agent claude`), setup
adds `mcp__plugin_handoff_handoff` to `permissions.allow` in
`.claude/settings.local.json`, merging with what is there and leaving every
other key alone. It says so in its summary. It does not add permissions for
build, test or git commands; the README keeps explaining those, since they
decide what an autopilot session may do.

### Hooks in a repo that was never set up

With no settings, `session-start` and `stop` exit quietly and quickly. Today
`stop` already returns early when autopilot is off; keep that as the first
check.

### Docs

Rewrite the README Quick start around: install the plugin, run
`/handoff:setup`, run it in the second repo or send an invite. Move the
manual server instructions under a "Run your own server" heading.

## Testing

- Unit: settings lookup order and parent-directory search; invite encode and
  decode, including malformed input; name cleaning and collisions; merging
  into an existing `settings.local.json`; token file reload.
- End to end, in temporary directories with `HANDOFF_HOME` set: setup in one
  repo, setup in a second, check both are paired, send a request and a reply
  through the CLI. Then stop the server and check the next command starts it.
- Invite: create one, join from a third directory, confirm `/v1/whoami`.
  Confirm `invite` without `-url` refuses on a loopback server.
- Launcher: resolution order with `HANDOFF_BIN` and a fake cached binary;
  `hook` with no binary exits 0 with no output; a checksum mismatch is
  rejected. The download can be tested against a local HTTP server.
- `make test` stays the single entry point and keeps passing.

## Added after review

- The launcher accepts a binary it finds only if its version is at least the
  plugin's (or a local `dev` build), so an old binary on `PATH` cannot block
  the download.
- A local server is identified by a random instance id served without
  authentication, so no token is ever sent to another program that took the
  port. Local repos read the port from the machine state, so the server can
  move ports safely.
- Setup reports when `HANDOFF_*` environment variables override the file. It
  does not edit the user's `env` settings.
- `plugin/.mcp.json` gives the three variables empty defaults; the binary
  treats empty as unset.

## Left to the builder

- Package layout for the new code.
- Exact wording of messages.
- How the detached server process is started and how long callers wait.
- How the token file reload is throttled.
- Whether the launcher caches which binary it resolved.
