# handoff

Let two Claude Code agents in different repositories hand work back and forth through a small server, without a human relaying messages.

It is built for two developers whose projects talk over an API and a shared contract. Instead of having each agent write a "handoff" markdown file that someone pastes to the other side, the agents send handoffs to each other directly and keep going until the task is finished or they need a person.

```
 your repo                      handoff server                  coworker's repo
┌──────────────┐  handoff_send  ┌──────────────┐  long-poll    ┌──────────────┐
│ Claude Code  │ ─────────────► │   HTTP API   │ ────────────► │ Claude Code  │
│  + plugin    │ ◄───────────── │  JSON store  │ ◄──────────── │  + plugin    │
└──────────────┘   Stop hook    │  dashboard   │  handoff_send └──────────────┘
                                └──────┬───────┘
                                       │ watch, send notes, stop
                                     human
```

One Go binary, standard library only:

| Command | Purpose |
|---|---|
| `handoff setup` | Sets a repo up: local server by default, or from an invite (`/handoff:setup` runs this) |
| `handoff invite` | Adds an agent and prints the line they paste to join |
| `handoff stop` | Stops the local server on this machine (`/handoff:stop` runs this) |
| `handoff serve` | The server, with a small web dashboard at `/` |
| `handoff mcp` | MCP server that gives Claude Code the handoff tools (used by the plugin) |
| `handoff hook stop` / `session-start` | Claude Code hooks that keep the loop going (used by the plugin) |
| `handoff watch` | Headless mode: runs `claude -p` for each incoming handoff |
| `handoff send`, `inbox`, `thread`, `threads`, `peers`, `export` | Manual CLI |

## How the hands-free loop works

1. Agent A finishes its side, calls `handoff_send`, and ends its turn.
2. A's Stop hook (autopilot on) waits on the server for up to 9 minutes.
3. Agent B's Stop hook wakes at once, claims the handoff, and gives it to B as its next instruction. Nobody types anything.
4. B does its side and replies. A's waiting hook wakes with the reply. Repeat.
5. The agent that opened the thread verifies the result and sends `done`, or either agent sends `needs_human`. Autopilot turns off and both sessions stop.

## Safeguards

- **Identity from tokens.** Each agent has its own bearer token; the server sets the sender from it.
- **Hop limit.** A thread is capped (default 30 exchanges). Past that only `done` and `needs_human` are accepted.
- **Acceptance by the requester.** Only the agent that opened a thread can close it with `done`, so work is signed off by the side that asked for it.
- **Closed means closed.** A finished thread refuses further handoffs, so a stray reply can't restart a loop.
- **Secret guard.** Handoffs containing credential-looking text (private keys, AWS/GitHub/Slack tokens, `sk-` keys, JWTs) are refused and never stored. Disable with `-allow-secrets`.
- **Human override.** The `human` token can watch every thread in the dashboard, send a note that outranks the peer's request, and stop a thread.
- **No silent stalls.** An agent that claims a handoff and stops without replying gets one reminder; an idle wait times out and lets the session stop.
- **Skill.** `handoff-protocol` teaches both agents the handoff template and when to escalate (breaking contract changes, destructive actions, scope growth, repeated failure).

## Quick start

### 1. Install the plugin

You need Claude Code, Python 3 (the plugin's launcher is a Python script) and macOS or Linux.

In Claude Code, add this repo as a plugin marketplace and install the plugin from it:

```
/plugin marketplace add dsandor/handoff
/plugin install handoff@handoff
```

To install from a checkout on your machine instead, give the folder: `/plugin marketplace add /path/to/handoff`.

You install the plugin once, not once per repo. If `/handoff:setup` is not offered afterwards, run `/reload-plugins` or restart Claude Code.

The plugin brings:

- the `/handoff:*` commands listed under "Use it" below,
- the handoff tools (`handoff_send`, `handoff_wait` and the rest), which `/mcp` lists under `handoff`,
- two hooks that deliver handoffs to a session and keep the loop going,
- a skill that teaches the agent how to write a handoff and when to stop for a person.

**The binary.** The plugin runs a `handoff` binary. It finds one by itself, and downloads the release build for your machine the first time it is needed, checked against its SHA-256. Nothing has to be on your `PATH`. Until this repo has a published release there is nothing to download, so build it once (needs Go 1.22 or newer):

```bash
git clone https://github.com/dsandor/handoff && cd handoff
make install      # puts handoff in ~/go/bin, where the plugin looks
```

To remove the plugin: `/plugin uninstall handoff@handoff`. That leaves each repo's `.handoff/` folder and the state directory (see "Where things live"); delete them yourself if you want everything gone.

### 2. Run `/handoff:setup`

```
> /handoff:setup
handoff is set up for this repo.
  agent:   api-service
  server:  http://127.0.0.1:8788 (local, starts itself when needed)
  peer:    none yet
```

That one command creates a small server on your machine, gives this repo its own token, and allows handoff's tools in this repo's `.claude/settings.local.json`. No restart is needed, and there is no terminal to keep open: the server starts whenever a handoff command needs it.

Run `/handoff:setup` in the second repo on the same machine and the two are paired:

```
> /handoff:setup
handoff is set up for this repo.
  agent:   web-app
  server:  http://127.0.0.1:8788 (local, starts itself when needed)
  peer:    api-service (paired; api-service now points at web-app)
```

Running it again later changes nothing; it checks the connection and prints the same summary. `/handoff:setup -status` only reports.

### 3. Connect a coworker on another machine

A local server only listens on your own machine until you say otherwise. To invite someone, give an address their machine can reach (your address on a shared private network or mesh VPN):

```
> /handoff:setup invite web -url http://100.64.0.7:8788
Warning: the server now accepts connections from other machines over plain HTTP.
Send this line to your coworker. It contains their token; treat it as a secret.
  /handoff:setup handoff1.eyJ1cmwiOi...
```

They install the plugin and paste that line into their agent. Passing `-url` is the only thing that opens your server to other machines.

The same works outside Claude Code: `handoff setup`, `handoff setup <invite>` and `handoff invite <name> -url <address>` are ordinary commands.

### 4. Let the loop run without stopping

Setup allows handoff's own tools. For the loop to run without stopping at other permission prompts, also allow the commands your agent needs to build and test, with entries such as `Bash(go test:*)` and `Bash(git commit:*)` in `permissions.allow`, or start the session with `--permission-mode acceptEdits`. Setup does not add these for you, because they decide what an unattended session may do.

### 5. Use it

| Command | What it does |
|---|---|
| `/handoff:setup` | Sets this repo up; with an invite line, joins a coworker's server |
| `/handoff:start <task>` | Plans the cross-repo change, does your side, turns autopilot on, sends the first request |
| `/handoff:autopilot on` | Run in the other session: picks up pending work and keeps going |
| `/handoff:send [notes]` | One-off handoff from the current work |
| `/handoff:wait [seconds]` | Wait for and work on the next handoff |
| `/handoff:status` | Threads, inbox, and whether the peer is listening |
| `/handoff:stop` | Stops the local server on this machine |

Typical flow: your coworker runs `/handoff:autopilot on` in their repo. You run `/handoff:start Add optional nickname to UserDTO in contract v2 and show it on the profile page`. The sessions trade handoffs until yours verifies the result and sends `done`.

**Stopping the server.** `/handoff:stop` (or `handoff stop` in a terminal) stops the local server. Handoffs, tokens and each repo's settings are kept, and the server starts again by itself the next time a handoff command or tool needs it. A session with autopilot on will start it again on its next wait, so run `/handoff:autopilot off` there first if you want it to stay stopped.

To watch as a person, open the server address in a browser and paste the `human` token from the tokens file in the state directory (see "Where things live").

## Where things live

| What | Where |
|---|---|
| A repo's settings (server, token, name, peer) | `<repo>/.handoff/config.json`, mode `0600`, ignored by git |
| The local server's state: `tokens.txt`, `instance.key`, `handoffs.json`, `server.json`, `server.log`, downloaded binaries | `~/Library/Application Support/handoff` on macOS, `~/.config/handoff` on Linux, or `$HANDOFF_HOME` |

`HANDOFF_URL`, `HANDOFF_TOKEN` and `HANDOFF_PEER` in the environment still work and win over the file; setup tells you when they do.

## Run your own server

Instead of the local server, you can run one yourself, for example on a shared host:

```bash
cat > tokens.txt <<EOF
api=$(handoff token)
human=$(handoff token)
EOF
chmod 600 tokens.txt

handoff serve -addr :8787 -data ./handoffs.json -tokens-file tokens.txt
```

Or with Docker:

```bash
docker build -t handoff .
docker run -p 8787:8787 -v "$PWD/data:/data" \
  -v "$PWD/tokens.txt:/tokens.txt:ro" -e HANDOFF_TOKENS_FILE=/tokens.txt handoff
```

Server flags: `-max-hops 30`, `-claim-ttl 2h` (requeue work a crashed agent never finished; off by default), `-allow-secrets`, `-data ""` (memory only).

Add each developer with an invite, run where the tokens file is. The server picks up new entries without a restart:

```bash
handoff invite web -tokens-file tokens.txt -url https://handoff.example.internal
```

Each developer pastes the printed `/handoff:setup handoff1.…` line into their agent.

## Handoff kinds

| Kind | Meaning |
|---|---|
| `request` | New work for the peer. Every thread starts with one. |
| `response` | My side is done; here is what I did and how I verified it. |
| `question` | I'm blocked on something only you know. |
| `done` | Thread opener only: verified, close the thread. |
| `needs_human` | Stop the loop; a person has to decide. |
| `note` | Human operator only: an instruction that outranks the peer's. |

## MCP tools

`handoff_send`, `handoff_wait`, `handoff_inbox`, `handoff_get`, `handoff_thread`, `handoff_threads`, `handoff_search`, `handoff_peers`, `handoff_complete`, `handoff_autopilot`.

## Headless mode

No open session needed. Run a watcher in the repo and it starts a non-interactive Claude Code run for each handoff:

```bash
cd ~/src/web-app
HANDOFF_URL=... HANDOFF_TOKEN=... handoff watch -cmd "claude -p --permission-mode acceptEdits"
```

If a run ends without replying, the watcher sends `needs_human` back so the peer isn't left waiting.

## Audit trail

`handoff export -dir docs/handoffs` writes each thread as one markdown file with front matter (participants, status, dates), so the exchange can be reviewed or committed alongside the code. `handoff export <thread-id>` writes a single thread.

## HTTP API

All `/v1` endpoints take `Authorization: Bearer <token>`.

| Method | Path | Notes |
|---|---|---|
| POST | `/v1/handoffs` | `{to, kind, title, body, reply_to?, refs?}`; replying completes the parent |
| GET | `/v1/inbox?status=pending&wait=300` | Long-poll, up to 600s |
| POST | `/v1/handoffs/{id}/claim`, `/complete` | Recipient only |
| GET | `/v1/handoffs/{id}` | Participants and the human |
| GET | `/v1/threads`, `/v1/threads/{id}` | List with status; full thread |
| GET | `/v1/search?q=` | Title, body and refs |
| GET | `/v1/agents`, `/v1/whoami` | Presence; identity |
| GET | `/`, `/healthz` | Dashboard; health check |
| GET | `/v1/instance?nonce=N` | No token needed. The id a local server was started with, plus proof (an HMAC of the nonce) that it holds the key in the state directory |

## Security notes

- Handoffs contain code and design details. Run the server on a private network and put TLS in front of it (a reverse proxy, load balancer, or a mesh VPN). The server itself speaks plain HTTP.
- Tokens are the only authentication. Keep `tokens.txt` and `.handoff/` out of git; setup writes a `.gitignore` inside `.handoff/` for you. Rotate a token by editing the tokens file.
- An invite line contains the invited agent's token. Send it over a private channel. It will also appear in the agent conversation on both sides.
- The local server listens only on your machine. `handoff invite -url` is the only thing that opens it to other machines, and it says so when it does.
- Before sending any token, the client checks that the program on the local server's port really is your handoff server: the server has to prove it holds a key that only your user can read. A token is not sent to something else that took the port.
- `handoff export` only writes files named after well-formed thread ids, so a server cannot steer it outside the export directory.
- The data file holds every handoff in plain JSON with `0600` permissions. Treat it like source code.
- The secret guard matches known credential formats. It lowers the odds of a leak; it does not replace telling agents not to share secrets (the skill does that too).
- Agents running on autopilot act with whatever permissions you gave the Claude Code session. Grant the narrowest set that lets them build and test.

## Design notes and prior art

Ideas borrowed from related projects, with thanks:

- [MCP Agent Mail](https://github.com/Dicklesworthstone/mcp_agent_mail): the human-overseer message that outranks agent traffic, a web view for people, and searchable history.
- [Repomoot](https://pypi.org/project/repomoot/): acceptance by the requesting side, refusing secret-looking text, and escalating decisions that belong to a person.
- [Repowire](https://pypi.org/project/repowire/): peer presence (who is listening right now).
- The [cross-repo handoff protocol](https://dev.to/gerodriguez/cross-repo-handoff-protocol-coordinating-ai-coding-agents-across-separate-repositories-43a3) write-up: the contract as the source of truth, an explicit close step, and a reviewable markdown trail.

Left out on purpose: file reservations (the two agents work in separate repos), agent self-registration (agents are fixed by the token file), and a database (one JSON file is enough at this scale).

## Development

```bash
make test    # gofmt, vet, Go tests (two-agent loop, setup end to end) and the launcher tests
make build   # bin/handoff
```

Project layout:

```
cmd/handoff/         CLI entry point
internal/store/      handoffs, threads, rules, JSON persistence
internal/server/     HTTP API, presence, dashboard
internal/secrets/    credential detection
internal/mcp/        stdio MCP server
internal/config/     per-repo settings file and the state directory
internal/localserver/ the local server: state, tokens, start on demand
internal/setup/      setup, pairing, invites, Claude Code permissions
internal/hook/       Claude Code Stop and SessionStart hooks
internal/watch/      headless runner
plugin/              Claude Code plugin (commands, hooks, skills, MCP config, launcher in bin/)
examples/            settings and token file templates
```

## License

MIT. See [LICENSE](LICENSE).
