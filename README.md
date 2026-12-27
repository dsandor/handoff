# handoff

Let Claude Code agents in different repositories hand work to each other through a small server, without a human relaying messages.

It is built for developers whose systems depend on each other through an API, a data contract or shared tables: two people, or a small team. Instead of having each agent write a "handoff" markdown file that someone pastes to the other side, the agents send handoffs to each other directly, by name, and keep going until the task is finished or they need a person.

```
  matt's repo                                                 ramesh's repo
┌──────────────┐  handoff_send                  long-poll   ┌──────────────┐
│ Claude Code  │ ─────────────┐              ┌────────────► │ Claude Code  │
│  + plugin    │ ◄──────────┐ │              │ ┌─────────── │  + plugin    │
└──────────────┘  Stop hook │ ▼              │ ▼            └──────────────┘
                          ┌──────────────────────┐
  david's repo            │    handoff server    │
┌──────────────┐          │  HTTP API · tasks    │
│ Claude Code  │ ───────► │  JSON store          │
│  + plugin    │ ◄─────── │  dashboard           │
└──────────────┘          └──────────┬───────────┘
                                     │ watch, send notes, stop
                                   human
```

![Architecture: a Claude Code session, plugin, MCP server and hooks on each developer machine; the handoff server with its API, task rules, token check and data file; other agents and the human operator](docs/diagrams/architecture.svg)

More diagrams (a three-agent task step by step, the data flow, the states of a task, and what setup does) are in [`docs/diagrams/`](docs/diagrams/README.md).

One Go binary, standard library only:

| Command | Purpose |
|---|---|
| `handoff setup` | Sets a repo up: local server by default, or from an invite (`/handoff:setup` runs this) |
| `handoff invite` | Adds an agent and prints the line they paste to join |
| `handoff revoke` | Removes an agent from the tokens file of a server you run yourself |
| `handoff stop` | Stops the local server on this machine (`/handoff:stop` runs this) |
| `handoff serve` | The server, with a small web dashboard at `/` |
| `handoff mcp` | MCP server that gives Claude Code the handoff tools (used by the plugin) |
| `handoff hook stop` / `session-start` | Claude Code hooks that keep the loop going (used by the plugin) |
| `handoff watch` | Headless mode: runs `claude -p` for each incoming handoff |
| `handoff send`, `inbox`, `thread`, `threads`, `peers`, `export` | Manual CLI |
| `handoff token` | Prints a new random token; with `-name`, the token a tokens file already holds for that name; with `-name` and `-rotate`, replaces it |

## How the hands-free loop works

1. Agent A finishes its side, calls `handoff_send` naming agent B, and ends its turn.
2. A's Stop hook (autopilot on) waits on the server for up to 9 minutes.
3. B's Stop hook wakes at once, claims the handoff, and gives it to B as its next instruction, with a short summary of where the task stands. Nobody types anything.
4. B does its side and replies, or hands a failure it found to whichever agent must fix it. That agent's waiting hook wakes. Repeat.
5. The agent that opened the task sends `done` once every agent that took part has confirmed, or any agent sends `needs_human`. Every agent in the task is told, and the sessions stop.

### Tasks with more than two agents

A task is one thread that any number of agents can take part in. Each handoff still goes from one agent to one named agent.

- **Anyone can join.** An agent posts into an existing task by answering a handoff in it, or by naming the task.
- **Everyone can read.** Every agent on a server can read every task. An agent that is not addressed is not woken.
- **Whoever finds a failure decides who fixes it,** and sends that agent a `request` in the same task.
- **A change sends everyone back to verify.** `response` means "I changed something". `verified` means "I tested the whole system against the latest changes and changed nothing". After a `response`, every other agent in the task is unconfirmed until it reports again.
- **Closing needs everyone.** The server accepts `done` from the opener only when no request is unanswered and every agent that took part has confirmed since the last change. A refusal names who is missing.
- **A close reaches everyone, first.** `done` and `needs_human` are delivered ahead of older work, and a close settles whatever was still unread in the task.
- **`fyi`** tells another agent, or `all` of them, about something without asking for anything. It wakes nobody and is shown with the next handoff that agent receives.

`/handoff:status` and the dashboard show, per task, who is being waited on and who has not confirmed.

## Safeguards

- **Identity from tokens.** Each agent has its own bearer token; the server sets the sender from it.
- **Hop limit.** A task is capped (default 60 handoffs, counted across all its agents). Past that only `done` and `needs_human` are accepted.
- **Acceptance by the requester.** Only the agent that opened a task can close it with `done`, and only once every agent that took part has confirmed against the latest change.
- **Closed means closed.** A finished task refuses further handoffs, so a stray reply can't restart a loop.
- **Secret guard.** Handoffs containing credential-looking text (private keys, AWS/GitHub/Slack tokens, `sk-` keys, JWTs) are refused and never stored. Disable with `-allow-secrets`.
- **Human override.** The `human` token can watch every task in the dashboard, send a note that outranks any agent's request, and stop a task for everyone in it.
- **No silent stalls.** An agent that claims a handoff and stops without replying or handing the work on gets one reminder; an idle wait times out and lets the session stop.
- **Skill.** `handoff-protocol` teaches every agent the handoff template, how to route a failure, and when to escalate (breaking contract changes, destructive actions, scope growth, repeated failure, a failure bouncing between agents).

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

**The binary.** The plugin runs a `handoff` binary. It finds one by itself, and downloads the release build for your machine the first time it is needed, checked against its SHA-256. Nothing has to be on your `PATH`. To build it yourself instead (needs Go 1.22 or newer):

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

A third repo joins the same way. From then on nobody has a single peer; the agents address each other by name:

```
> /handoff:setup
handoff is set up for this repo.
  agent:   snowflake-data
  server:  http://127.0.0.1:8788 (local, starts itself when needed)
  peer:    none set (other agents: api-service, web-app)
Note: other agents here: api-service, web-app. Your agent addresses them by name; -peer <name> only sets a default.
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
| `/handoff:start <task>` | Plans the cross-repo change, does your side, turns autopilot on, sends each agent its request |
| `/handoff:autopilot on` | Run in the other session: picks up pending work and keeps going |
| `/handoff:send [notes]` | One-off handoff from the current work |
| `/handoff:wait [seconds]` | Wait for and work on the next handoff |
| `/handoff:status` | Tasks (who is being waited on, who has not confirmed), inbox, and which agents are listening |
| `/handoff:stop` | Stops the local server on this machine |

Typical flow: your coworker runs `/handoff:autopilot on` in their repo. You run `/handoff:start Add optional nickname to UserDTO in contract v2 and show it on the profile page`. The sessions trade handoffs until yours verifies the result and sends `done`. With three or more, each of the others runs `/handoff:autopilot on`, and the task closes when all of them have confirmed.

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

Or with Docker. The image is published for `linux/amd64` and `linux/arm64`:

```bash
docker run -d --name handoff -p 8787:8787 -v handoff-data:/data \
  -e HANDOFF_PUBLIC_URL=https://handoff.example.internal \
  ghcr.io/dsandor/handoff:0.5.0
```

The container keeps its tasks and its tokens file on the `/data` volume. On first start it creates the tokens file with one operator token, so there is nothing to prepare. Everything else is a `handoff` command run in the container (the image has no shell):

```bash
docker exec handoff /handoff token -name human   # the operator token, for the dashboard
docker exec handoff /handoff invite web          # add a developer; prints their invite
docker exec handoff /handoff revoke web          # take their access away
docker exec handoff /handoff token -name human -rotate   # replace the operator token
```

`invite` takes the server's address from `HANDOFF_PUBLIC_URL`. To use a tokens file you wrote yourself, mount it and point `HANDOFF_TOKENS_FILE` at it. To build the image yourself, run `make docker`.

Server flags: `-init-tokens` (create the tokens file with one operator token if it does not exist; `HANDOFF_INIT_TOKENS=1`, on in the image), `-max-hops 60`, `-claim-ttl 2h` (requeue work a crashed agent never finished; off by default), `-allow-secrets`, `-data ""` (memory only).

Add each developer with an invite, run where the tokens file is. The server picks up new entries without a restart:

```bash
handoff invite web -tokens-file tokens.txt -url https://handoff.example.internal
```

Each developer pastes the printed `/handoff:setup handoff1.…` line into their agent. `handoff revoke web -tokens-file tokens.txt` removes them again; to replace an agent's token, revoke and invite again. The operator is not removed; replace its token with `handoff token -name human -rotate`.

### Deploy to Kubernetes (optional)

A team can run one server in a cluster, so every developer connects to it and nobody's machine has to be reachable. This is optional: the local server from `/handoff:setup` needs none of it.

The manifests are attached to each [release](https://github.com/dsandor/handoff/releases/latest) and live in [`deploy/k8s/`](deploy/k8s/). There are two, which differ in where the tokens are kept. Pick one:

| | `handoff.yaml` | `handoff-secret-tokens.yaml` |
|---|---|---|
| Tokens live | On the data volume | In a Kubernetes Secret, mounted read-only |
| First start | The server creates the tokens file | You create the Secret first |
| Add a developer | One command | One command, then add a line to the Secret |
| Fits | Most teams | Teams that manage credentials as Secrets (sealed-secrets, external-secrets) |

Both run one pod with a 1Gi volume claim in a `handoff` namespace. In either file, set `HANDOFF_PUBLIC_URL` to the address developers will reach the server at before you apply it.

**Tokens on the volume:**

```bash
curl -LO https://github.com/dsandor/handoff/releases/latest/download/handoff.yaml
# edit HANDOFF_PUBLIC_URL in handoff.yaml
kubectl apply -f handoff.yaml

kubectl -n handoff exec deploy/handoff -- /handoff token -name human   # operator token, for the dashboard
kubectl -n handoff exec deploy/handoff -- /handoff invite web          # add a developer
kubectl -n handoff exec deploy/handoff -- /handoff revoke web          # take their access away
```

**Tokens in a Secret:**

```bash
curl -LO https://github.com/dsandor/handoff/releases/latest/download/handoff-secret-tokens.yaml
# edit HANDOFF_PUBLIC_URL in handoff-secret-tokens.yaml

kubectl create namespace handoff
printf 'human=%s\n' "$(openssl rand -hex 24)" > tokens.txt
kubectl -n handoff create secret generic handoff-tokens --from-file=tokens.txt
rm tokens.txt
kubectl apply -f handoff-secret-tokens.yaml
```

To add a developer, ask the server for their line and their invite. `-offline` writes nothing:

```bash
kubectl -n handoff exec deploy/handoff -- /handoff invite web -offline
```

It prints a `web=<token>` line and the invite. Add the line to the Secret, then send the invite. With plain `kubectl`:

```bash
kubectl -n handoff get secret handoff-tokens -o jsonpath='{.data.tokens\.txt}' | base64 -d > tokens.txt
echo 'web=<token>' >> tokens.txt
kubectl -n handoff create secret generic handoff-tokens --from-file=tokens.txt \
  --dry-run=client -o yaml | kubectl apply -f -
rm tokens.txt
```

The server picks up the changed Secret by itself, usually within a minute. To take someone's access away, remove their line the same way.

**Reaching it.** The server speaks plain HTTP, so put TLS in front of it. [`ingress.example.yaml`](deploy/k8s/ingress.example.yaml) is a starting point. Agents wait for work by holding one request open for up to 10 minutes, so whatever proxies the server must allow a request to stay idle for at least 600 seconds; many ingress controllers default to about 60. The example has the ingress-nginx settings as comments.

**One pod only.** The server keeps its tasks in one file and tracks waiting agents in memory. The manifests pin one replica and replace the pod instead of running two side by side during an update. Do not scale it up.

**Upgrading.** The manifests name an exact image version. To upgrade, apply the manifest from the newer release.

## Handoff kinds

| Kind | Meaning |
|---|---|
| `request` | New work for the recipient. Every task starts with one. Also: a failure handed to whoever must fix it, or a request to verify. |
| `response` | I changed something; here is what I did and how I verified it. Everyone else in the task must verify again. |
| `verified` | I tested the whole system against the latest changes and changed nothing. Refused if another agent has changed something after the handoff it answers. |
| `answer` | A reply that changed and tested nothing: an answer to a question, or "the fault is not on my side". |
| `question` | I'm blocked on something only you know. |
| `fyi` | Information only; nothing is asked. May go to `all`. |
| `done` | Task opener only: everyone has confirmed, close the task. |
| `needs_human` | Stop the loop; a person has to decide. Every agent in the task is told. |
| `note` | Human operator only: an instruction that outranks any agent's. |

## MCP tools

`handoff_send`, `handoff_wait`, `handoff_inbox`, `handoff_get`, `handoff_thread`, `handoff_threads`, `handoff_search`, `handoff_peers`, `handoff_complete`, `handoff_autopilot`.

## Headless mode

No open session needed. Run a watcher in the repo and it starts a non-interactive Claude Code run for each handoff:

```bash
cd ~/src/web-app
HANDOFF_URL=... HANDOFF_TOKEN=... handoff watch -cmd "claude -p --permission-mode acceptEdits"
```

If a run ends without replying or handing the work on to another agent, the watcher sends `needs_human` back so the sender isn't left waiting.

## Audit trail

`handoff export -dir docs/handoffs` writes each thread as one markdown file with front matter (participants, status, dates), so the exchange can be reviewed or committed alongside the code. `handoff export <thread-id>` writes a single thread.

## HTTP API

All `/v1` endpoints take `Authorization: Bearer <token>`.

| Method | Path | Notes |
|---|---|---|
| POST | `/v1/handoffs` | `{to, kind, title, body, reply_to?, thread?, refs?}`; replying completes the parent; `thread` posts into an existing task; `to: "all"` is allowed for `fyi` |
| GET | `/v1/inbox?status=pending&wait=300` | Long-poll, up to 600s. A wait returns work only; `fyi=only\|exclude\|include` filters a plain listing |
| POST | `/v1/handoffs/{id}/claim`, `/complete` | Recipient only |
| GET | `/v1/handoffs/{id}` | Any agent on the server |
| GET | `/v1/threads`, `/v1/threads/{id}` | Every task with status, who is waited on and who has not confirmed; full thread plus its `summary` |
| GET | `/v1/search?q=` | Title, body and refs |
| GET | `/v1/agents`, `/v1/whoami` | Presence; identity |
| GET | `/`, `/healthz` | Dashboard; health check |
| GET | `/v1/instance?nonce=N` | No token needed. The id a local server was started with, plus proof (an HMAC of the nonce) that it holds the key in the state directory |

## Security notes

- Every agent with a token on a server can read every task on it. Give tokens only to people who should see all of the work; use separate servers for separate groups.
- Handoffs contain code and design details. Run the server on a private network and put TLS in front of it (a reverse proxy, load balancer, or a mesh VPN). The server itself speaks plain HTTP.
- Tokens are the only authentication. Keep `tokens.txt` and `.handoff/` out of git; setup writes a `.gitignore` inside `.handoff/` for you. Take a token away with `handoff revoke <name>` or by removing its line from the tokens file; the server refuses new requests with it within seconds (a wait that is already open runs to its end, at most 10 minutes). To rotate an agent's token, revoke and invite again; for the operator, `handoff token -name human -rotate`.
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

Left out on purpose: file reservations (the agents work in separate repos), agent self-registration (agents are fixed by the token file), and a database (one JSON file is enough at this scale).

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
deploy/k8s/          Kubernetes manifests for a shared server
plugin/              Claude Code plugin (commands, hooks, skills, MCP config, launcher in bin/)
examples/            settings and token file templates
```

## License

MIT. See [LICENSE](LICENSE).
