# One-Command Setup Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `/handoff:setup` in a repo leaves it ready to send and receive handoffs: local server by default, a second local repo pairs itself, a remote peer joins with a one-line invite.

**Architecture:** The Go binary gains `setup` and `invite` subcommands and reads its settings from `<project>/.handoff/config.json` as well as the environment. A local server keeps its state in one machine-wide directory and is started on demand by any command that needs it. The plugin calls a Python launcher that finds or fetches the binary.

**Tech Stack:** Go 1.22 standard library only; Python 3 standard library for the launcher; GitHub Actions for release builds.

**Spec:** `docs/superpowers/specs/2026-12-27-one-command-setup-design.md`

## Global Constraints

- Go standard library only. No new module dependencies.
- Scripts are Python 3 (standard library only). No shell scripts.
- Environment variables win over the settings file for URL, token and peer.
- Every file holding a token is written with mode `0600`; `.handoff/.gitignore` containing `*` is written whenever `.handoff/` is created.
- The local server binds `127.0.0.1` unless the user passes `-url` to `handoff invite`.
- A hook never downloads anything and exits quietly in a repo with no settings.
- `setup` never regenerates an existing token.
- Windows is out of scope. macOS and Linux, amd64 and arm64.
- State directory: `HANDOFF_HOME` if set, else `handoff/` under `os.UserConfigDir()`. On macOS that path contains a space; never build a command line by joining strings.
- This checkout is not a git repo and the owner commits only on request: there are no commit steps. Each task ends with `make test` passing instead.
- `make test` (gofmt, vet, `go test -race`, launcher tests) is the single gate.

## Review Focus

1. **The recorded port now belongs to another program.** `/healthz` answering is not proof it is our server, and a token must never be sent to a stranger. The server is identified by an unauthenticated instance id before any token goes out; if the port is not ours, pick a new one. Test in Task 3.
2. **`.claude/settings.local.json` exists but is not valid JSON.** Setup must leave it untouched and say so, and still finish the rest. Test in Task 7.
3. **Setup run from a subdirectory of a repo that is already set up.** It must report on the parent's settings, not create a nested `.handoff/`. Test in Task 5.
4. **The invite is pasted with extras:** surrounding whitespace or quotes, or the whole `/handoff:setup handoff1.…` line. It must still decode. Test in Task 6.
5. **Old environment settings still present** (`HANDOFF_URL` in `settings.local.json` from a manual setup) pointing somewhere else than the file. `setup -status` must show which source is in effect and warn. Test in Task 5.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/config/config.go` (new) | Settings file: load, save, parent search, env override, state directory |
| `internal/server/server.go` | Token file reload |
| `internal/localserver/localserver.go` (new) | Machine-wide state, port choice, detached start, `Connect` |
| `internal/setup/setup.go` (new) | Local setup, naming, pairing, status |
| `internal/setup/invite.go` (new) | Invite encode/decode, create, join, opening to the network |
| `internal/setup/claude.go` (new) | Merge into `.claude/settings.local.json` |
| `internal/mcp/mcp.go`, `internal/hook/hook.go` | Resolve settings per call |
| `cmd/handoff/main.go` | Wire subcommands; version variable; single-agent start |
| `plugin/bin/handoff` (new) | Python launcher |
| `plugin/tests/test_launcher.py` (new) | Launcher tests |
| `plugin/.mcp.json`, `plugin/hooks/hooks.json`, `plugin/commands/setup.md` | Plugin wiring |
| `.github/workflows/release.yml` (new), `Makefile`, `.github/workflows/ci.yml`, `README.md` | Release builds, test gate, docs |

---

### Task 1: Settings file

**Files:**
- Create: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  ```go
  type Config struct {
      URL   string `json:"url"`
      Token string `json:"token"`
      Name  string `json:"name,omitempty"`
      Peer  string `json:"peer,omitempty"`
      Local bool   `json:"local,omitempty"`
  }
  func Path(dir string) string                    // <dir>/.handoff/config.json
  func Find(dir string) (projectDir string, ok bool) // dir or nearest parent holding a config
  func Load(dir string) (Config, error)           // file only; os.ErrNotExist if none in dir
  func Save(dir string, c Config) error           // 0600, creates .handoff/ and .handoff/.gitignore ("*\n")
  func Resolve(dir string) (c Config, projectDir string, overridden []string, err error)
  func Home() (string, error)                     // HANDOFF_HOME, else UserConfigDir()/handoff
  var ErrNotSetUp = errors.New("handoff is not set up for this project; run /handoff:setup (or `handoff setup`)")
  ```
  `Resolve` finds the file via `Find`, then overlays `HANDOFF_URL`, `HANDOFF_TOKEN`, `HANDOFF_PEER` when set. `overridden` lists the env names that replaced a different file value. It returns `ErrNotSetUp` when URL or token is still empty. When `HANDOFF_URL` overrides the file, `Local` is forced to false.

- [ ] **Step 1: Write failing tests** in `config_test.go` (use `t.TempDir()`, `t.Setenv`):
  - `TestSaveLoadRoundTrip`: saved file has mode `0600`; `.handoff/.gitignore` equals `"*\n"`; `Load` returns the same struct.
  - `TestFindWalksUp`: config in `root`, `Find(root/a/b)` returns `root, true`; `Find` of an unrelated dir returns `"", false`.
  - `TestResolveEnvWins`: file URL `http://127.0.0.1:1`, `HANDOFF_URL=http://other:2` gives URL `http://other:2`, `Local == false`, `overridden == []string{"HANDOFF_URL"}`.
  - `TestResolveEnvOnly`: no file, both env vars set, no error, `projectDir == dir`.
  - `TestResolveNotSetUp`: no file, no env, `errors.Is(err, ErrNotSetUp)`.
  - `TestHome`: `HANDOFF_HOME=/x` returns `/x`.
- [ ] **Step 2:** `go test ./internal/config/` fails to compile.
- [ ] **Step 3:** Implement `config.go`. `Save` writes to a temp file in the same directory and renames.
- [ ] **Step 4:** `go test -race ./internal/config/` passes.

### Task 2: Server accepts new tokens without a restart, and starts with one agent

**Files:**
- Modify: `internal/server/server.go` (`Options`, `srv`, `New`, `auth`, `agents`)
- Modify: `cmd/handoff/main.go` (`serve`, `version`)
- Test: `internal/server/server_test.go`

**Interfaces:**
- Produces:
  ```go
  // server.Options gains:
  TokensFile string // when set, re-read on an unknown token if the file's mtime changed
  func ParseTokens(lines []string) (map[string]string, error) // name -> token; same rules as serve today
  ```
  `ParseTokens` is the loop currently inside `serve` (skip blanks and `#`, `name=token`, token at least 16 characters), moved so `serve` and the reload share it.
- `main.go`: `var version = "dev"` set by `-ldflags "-X main.version=…"`; `handoff version` prints `handoff <version>`. Replace the `workers < 2` check with `workers < 1`, message `need at least one agent`.

- [ ] **Step 1: Write failing tests:**
  - `TestTokenReload`: start with a tokens file holding `api` only and `Options{TokensFile: path}`; a request with `web`'s token gets 401; append `web=<tok>`, set the file's mtime forward with `os.Chtimes`; the same request now gets 200 and `/v1/agents` lists `web`.
  - `TestTokenReloadIgnoresBadFile`: overwrite the file with `web=short`; `api`'s token still works.
  - `TestParseTokens`: comment and blank lines skipped; `x=short` errors.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement. Guard `tokens` and `pres` with the existing mutex; on reload add missing `pres` entries and call `st.SetObserver` for `human`. Reload at most once per second. A reload that fails to parse keeps the current tokens and logs once.
- [ ] **Step 4:** `go test -race ./internal/server/` passes, including the existing tests.

### Task 3: Local server state and start on demand

**Files:**
- Create: `internal/localserver/localserver.go`
- Test: `internal/localserver/localserver_test.go`

**Interfaces:**
- Consumes: `config.Home`, `config.Resolve`, `config.Config`, `server.ParseTokens`.
- Produces:
  ```go
  type State struct {
      Port      int    `json:"port"`
      Listen    string `json:"listen"`               // "127.0.0.1" or "" (all interfaces)
      PublicURL string `json:"public_url,omitempty"` // set by invite -url
      PID       int    `json:"pid,omitempty"`
      Instance  string `json:"instance"`             // random id, not a secret
  }
  func (s State) URL() string                         // http://127.0.0.1:<port>
  func LoadState(home string) (State, error)          // os.ErrNotExist before first setup
  func SaveState(home string, s State) error
  func TokensPath(home string) string                 // <home>/tokens.txt
  func AddToken(tokensFile, name string) (token string, created bool, err error) // returns existing token if name present
  func LookupToken(tokensFile, name string) (string, bool)
  func Agents(home string) (map[string]string, error) // agents.json: name -> project dir
  func SetAgent(home, name, projectDir string) error
  func Init(home string) (State, error)               // first use: dir 0700, free port from 8787 up, human token
  func Ensure(home string) error                      // healthy and ours, else start; waits up to 5s
  func Stop(home string) error                        // SIGTERM the recorded PID, wait up to 5s
  func Connect(dir string) (*client.Client, config.Config, error) // Resolve; if cfg.Local, Ensure; build client
  var Executable = os.Executable                      // overridable in tests
  ```
  "Healthy and ours" means `GET /v1/instance` (no `Authorization` header) returns `{"instance": <State.Instance>}`. No token is sent until that check passes. Task 2's server gains `Options.Instance string` and the `GET /v1/instance` route (404 when empty), and `serve` gains `-instance`. For a config with `Local: true`, `Connect` takes the URL from `State.URL()`, not from the file, so moving ports never strands a repo. `Ensure` starts `Executable() serve -addr <listen>:<port> -instance <id> -data <home>/handoffs.json -tokens-file <home>/tokens.txt` with `exec.Command` (argument slice, never a joined string), `SysProcAttr{Setsid: true}`, stdout and stderr appended to `<home>/server.log`, stdin nil, then `Process.Release()`. If the recorded port is held by something that is not ours, `Ensure` picks the next free port, saves it, and starts there. `Init` and `AddToken` hold an exclusive `flock` on `<home>/.lock` so two setups cannot both create state.

- [ ] **Step 1: Write failing tests.** `TestMain` builds the real binary once into a temp dir (`go build -o … ../../cmd/handoff`) and points `Executable` at it; each test sets `HANDOFF_HOME` to `t.TempDir()` and stops the server in `t.Cleanup`.
  - `TestInitPicksFreePort`: occupy 8787 with a `net.Listen` if free; `Init` returns a different port; `tokens.txt` is `0600` and has a `human` line.
  - `TestEnsureStartsAndIsIdempotent`: `Ensure` twice; one process; `whoami` with the human token returns 200.
  - `TestConnectFollowsPortChange`: a `Local` config whose file URL has a stale port still connects, using the state's port.
  - `TestEnsureRestartsAfterStop`: `Ensure`, `Stop`, `Ensure`; healthy again.
  - `TestEnsurePortTakenByStranger` (Review Focus 1): after `Init`, start an `httptest`-style listener on the recorded port that answers 200 `ok` to everything and records request headers; `Ensure` moves to a new port and saves it, and the stranger never saw an `Authorization` header.
  - `TestAddTokenIdempotent`: second call for the same name returns the same token, `created == false`.
  - `TestConnectNotLocalDoesNotStart`: config with `Local: false` and an unreachable URL; `Connect` returns a client and starts nothing (no `server.json` written).
  - `TestHomeWithSpace`: `HANDOFF_HOME` set to a directory named `has space`; `Ensure` works.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/localserver/` passes.

### Task 4: Every caller resolves settings per call

**Files:**
- Modify: `internal/client/client.go` (keep `FromEnv` as is)
- Modify: `internal/mcp/mcp.go` (`Server`, `New`, tool dispatch around lines 43-57 and 252-262)
- Modify: `internal/hook/hook.go` (`SessionStart`, `Stop`)
- Modify: `cmd/handoff/main.go` (`mcp` case, `mustClient`)
- Test: `internal/hook/e2e_test.go`, `internal/mcp/mcp_test.go` (new)

**Interfaces:**
- Consumes: `localserver.Connect(dir)`.
- Produces:
  ```go
  // mcp
  type Resolver func() (c *client.Client, peer string, err error)
  func NewLazy(dir string, r Resolver) *Server // r is called on every tool call
  func New(c *client.Client) *Server           // unchanged behaviour, built on NewLazy
  ```
  `main.go` `mcp` case uses `NewLazy(format.ProjectDir(), …)` with `localserver.Connect`. `mustClient` uses `localserver.Connect(format.ProjectDir())`. Hooks call `localserver.Connect(i.Cwd)`.

- [ ] **Step 1: Write failing tests:**
  - `TestToolsWorkAfterSetup` (`mcp_test.go`): `NewLazy` with a resolver that first returns `config.ErrNotSetUp`; `handoff_peers` returns `isError` with text containing `run /handoff:setup`; flip the resolver to a working client; the same call succeeds on the same server instance.
  - `TestHooksQuietWhenNotSetUp` (`e2e_test.go`): no env, empty temp dir with autopilot off; `hook.Stop` and `hook.SessionStart` write nothing and return within 500ms.
  - `TestStopReadsConfigFile`: no `HANDOFF_URL`/`HANDOFF_TOKEN` env; a `config.json` in the dir pointing at the test server; autopilot on; a pending handoff is delivered by `hook.Stop`.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement. In `Stop`, keep the autopilot check first; with autopilot on and no settings, emit the existing `systemMessage` form with `ErrNotSetUp`'s text. `SessionStart` with no settings returns silently.
- [ ] **Step 4:** `go test -race ./...` passes, including the existing two-agent loop test unchanged.

### Task 5: `handoff setup` for the local case

**Files:**
- Create: `internal/setup/setup.go`
- Modify: `cmd/handoff/main.go` (add `setup` case and usage line)
- Test: `internal/setup/setup_test.go`

**Interfaces:**
- Consumes: Tasks 1 and 3.
- Produces:
  ```go
  type Options struct {
      Dir   string // starting directory
      Name  string // -name
      Peer  string // -peer
      Agent string // -agent, "claude" or ""
      Out   io.Writer
  }
  type Result struct {
      ProjectDir, Name, URL, Peer string
      Local, Created, Paired     bool
      Notes                      []string
  }
  func Local(o Options) (Result, error)
  func Status(o Options) (Result, error) // changes nothing
  func CleanName(s string) (string, error)
  func Print(w io.Writer, r Result)
  ```
- Behaviour:
  - Project directory: `config.Find(o.Dir)` if it finds one, else `o.Dir`.
  - Already set up (file exists): do not touch token or name. If `Local`, `Ensure`. Check `/v1/whoami` equals `Name`. Fill a missing peer if `-peer` was given or pairing now applies. `Created == false`.
  - Not set up: `Init` if no state, `Ensure`, name from `-name` or `CleanName(filepath.Base(projectDir))`, refuse a name already mapped to a different directory in `agents.json` (error text suggests `-name`), `AddToken`, `SetAgent`, `config.Save` with `Local: true`.
  - Pairing: other agents = `agents.json` minus this one. Exactly one: set this peer to it, and if that project's config has an empty peer, set it to this name; `Paired = true`. More than one and no `-peer`: add a note listing the names and `rerun with -peer <name>`. `-peer` naming an unknown agent is an error.
  - `CleanName`: lower-case, runs of characters outside `[a-z0-9-]` become one `-`, trim `-`; empty or `human` returns an error whose text contains `-name`.
  - `Print` produces the summary shown in the spec's "What the user sees", plus one line per note. It never prints a token.
  - `Local` and `Status` both add a note per entry in `Resolve`'s `overridden`: `HANDOFF_URL in the environment overrides .handoff/config.json`.
- CLI: `handoff setup [-name N] [-peer P] [-agent A] [-status] [invite]`. With no positional argument call `Local`; the positional form is Task 6. Exit 1 with the error on failure.

- [ ] **Step 1: Write failing tests** (shared `TestMain` building the binary as in Task 3; each test has its own `HANDOFF_HOME`):
  - `TestFirstSetup`: `Local` in `…/api-service`; result name `api-service`, `Local`, `Created`, no peer; config file `0600`; `whoami` with the config's token returns `api-service`.
  - `TestSecondSetupPairs`: then `Local` in `…/web-app`; its peer is `api-service`, `Paired`; reloading the first repo's config shows peer `web-app`.
  - `TestRerunChangesNothing`: `Local` twice in one repo; token identical; `Created == false`.
  - `TestRerunRestartsServer`: `localserver.Stop`, then `Local`; succeeds and the server answers.
  - `TestThirdRepoNeedsPeer`: third repo gets no peer and a note containing `-peer`; rerun with `Peer: "api-service"` sets it.
  - `TestNameCollision`: two different directories both named `app`; second errors mentioning `-name`; with `Name: "app2"` it succeeds.
  - `TestCleanName`: `"My App_v2"` gives `my-app-v2`; `"___"` and `"Human"` error.
  - `TestSetupFromSubdirectory` (Review Focus 3): after setup in `root`, `Local` with `Dir: root/pkg/x` returns `ProjectDir == root`, and `root/pkg/x/.handoff` does not exist.
  - `TestStatusReportsEnvOverride` (Review Focus 5): after setup, `t.Setenv("HANDOFF_URL", "http://127.0.0.1:9")`; `Status` notes contain `HANDOFF_URL in the environment overrides`.
  - `TestPrintHidesToken`: `Print` output does not contain the token.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement `setup.go` and the CLI case.
- [ ] **Step 4:** `go test -race ./internal/setup/` passes.

### Task 6: Invites

**Files:**
- Create: `internal/setup/invite.go`
- Modify: `cmd/handoff/main.go` (add `invite` case; `setup <invite>` positional)
- Test: `internal/setup/invite_test.go`

**Interfaces:**
- Consumes: Tasks 1, 3, 5.
- Produces:
  ```go
  type Invite struct{ URL, Token, Name, Peer string } // json: url, token, name, peer
  func Encode(i Invite) string            // "handoff1." + base64.RawURLEncoding(json)
  func Decode(s string) (Invite, error)
  type InviteOptions struct {
      Dir, Name, URL, TokensFile string
      Out io.Writer
  }
  func CreateInvite(o InviteOptions) (string, error)
  func Join(o Options, invite string) (Result, error)
  ```
- Behaviour:
  - `Decode` trims whitespace and surrounding quotes or backticks, and uses the last whitespace-separated field that starts with `handoff1.`. It rejects a missing prefix, bad base64, bad JSON, an empty URL, token or name, and a URL whose scheme is not `http` or `https`.
  - `CreateInvite`, local server (no `-tokens-file`): requires this repo to be set up locally. If the state's `Listen` is `127.0.0.1` and no `-url` is given, return an error whose text contains `only listens on this machine` and `-url`. With `-url`: set `Listen = ""` and `PublicURL`, `Stop`, `Ensure`, and write to `o.Out` the line `Warning: the server now accepts connections from other machines over plain HTTP.` Then `AddToken(name)`, refuse a name already owned by a local project, set this repo's peer to `name` if empty, and return `Encode` with `Peer` = this repo's name and `URL` = the public URL.
  - `CreateInvite` with `-tokens-file`: requires `-url`; `AddToken` on that file; `Peer` from this repo's config if any; starts and stops nothing.
  - `Join`: decode; check `GET /v1/whoami` at the invite URL with its token returns the invite's name (10s timeout); only then `config.Save` with `Local: false`. An existing config with a different token is not overwritten: error containing `already set up`.
  - CLI: `handoff invite <name> [-url U] [-tokens-file F]` prints one explanatory line (`Send this line to your coworker. It contains their token; treat it as a secret.`) and then `/handoff:setup <invite>`.

- [ ] **Step 1: Write failing tests:**
  - `TestEncodeDecodeRoundTrip`.
  - `TestDecodeTolerant` (Review Focus 4): `"  \"" + inv + "\"\n"`, `` "`"+inv+"`" ``, and `"/handoff:setup " + inv` all decode to the same value.
  - `TestDecodeRejects`: `"nope"`, `"handoff1.!!!"`, valid base64 of `{}`, and a `ftp://` URL each error.
  - `TestInviteRefusesLoopback`: local setup, `CreateInvite` without `URL` errors with `only listens on this machine`; state is unchanged.
  - `TestInviteOpensServerAndJoinWorks`: `CreateInvite` with `URL: "http://127.0.0.1:<port>"`; state `Listen == ""`; the output contains the warning; `Join` from a third directory writes a config with `Local == false`, name `web`, peer equal to the inviter; the inviter's peer is now `web`; a handoff sent by the inviter appears in the joiner's inbox.
  - `TestJoinBadTokenWritesNothing`: an invite with a wrong token; `Join` errors; no `.handoff/config.json` exists.
  - `TestJoinDoesNotOverwrite`: `Join` in a repo already set up errors with `already set up`.
  - `TestInviteWithTokensFile`: external tokens file plus `URL`; the file gains the name; no `server.json` is created in `HANDOFF_HOME`.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/setup/` passes.

### Task 7: Allow handoff's own tools in Claude Code

**Files:**
- Create: `internal/setup/claude.go`
- Modify: `internal/setup/setup.go` (`Local` and `Join` call it when `Agent == "claude"`)
- Test: `internal/setup/claude_test.go`

**Interfaces:**
- Produces: `func AllowClaudeTools(projectDir string) (changed bool, err error)`, with `const ClaudeToolPermission = "mcp__plugin_handoff_handoff"`.
- Behaviour: read `<projectDir>/.claude/settings.local.json` into `map[string]json.RawMessage`; add the constant to `permissions.allow` if absent; write back with two-space indent and every other key preserved byte-for-value. Missing file: create it with only that entry. Invalid JSON, or `permissions`/`allow` of an unexpected type: return an error and write nothing. `Local`/`Join` turn that error into a note (`could not update .claude/settings.local.json: …; add "mcp__plugin_handoff_handoff" to permissions.allow yourself`) and still succeed. On change, add the note `allowed handoff's tools in .claude/settings.local.json`.

- [ ] **Step 1: Write failing tests:**
  - `TestAllowCreatesFile`.
  - `TestAllowMergesAndPreserves`: existing file with `env`, `permissions.allow: ["Bash(go test:*)"]` and `permissions.deny`; all survive; the entry is appended once; a second call returns `changed == false`.
  - `TestAllowInvalidJSONUntouched` (Review Focus 2): file content `{not json`; error returned; file bytes unchanged; `Local` with `Agent: "claude"` still succeeds with a note containing `could not update`.
  - `TestNoAgentNoWrite`: `Agent: ""` creates no `.claude/` directory.
- [ ] **Step 2:** Run, see failures.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/setup/` passes.

### Task 8: Launcher and plugin wiring

**Files:**
- Create: `plugin/bin/handoff` (Python 3, executable, `#!/usr/bin/env python3`)
- Create: `plugin/tests/test_launcher.py`
- Create: `plugin/commands/setup.md`
- Modify: `plugin/.mcp.json`, `plugin/hooks/hooks.json`
- Modify: `Makefile`, `.github/workflows/ci.yml`

**Interfaces:**
- Consumes: the binary's `setup`, `invite`, `mcp`, `hook` subcommands.
- Launcher behaviour:
  - Version: `version` from `../.claude-plugin/plugin.json` next to the script.
  - State directory: same rule as `config.Home` (`HANDOFF_HOME`; else `~/Library/Application Support/handoff` on macOS, `$XDG_CONFIG_HOME/handoff` or `~/.config/handoff` on Linux).
  - A found binary is accepted only if `<binary> version` prints `handoff dev` or a version equal to or newer than the plugin's (numeric compare of dotted parts); otherwise the launcher moves to the next candidate. `HANDOFF_BIN` is exempt. This stops an old 0.2.0 on `PATH`, which has no `setup`, from blocking the download.
  - Resolution order: `HANDOFF_BIN`; `<state>/bin/handoff-<version>`; `handoff` on `PATH` (skipping the launcher itself, compared by real path); `<go env GOPATH>/bin/handoff` if `go` exists, else `~/go/bin/handoff`. Then `os.execv` with all arguments.
  - Nothing found and first argument is `hook`: exit 0, no output.
  - Nothing found and first argument is `setup`, `invite` or `mcp`: download `https://github.com/dsandor/handoff/releases/download/v<version>/handoff_<os>_<arch>` (`darwin`/`linux`, `amd64`/`arm64`) and `checksums.txt` from the same release (base URL overridable with `HANDOFF_RELEASE_URL`, 20s timeout), verify SHA-256, write to a temp file, `chmod 0755`, rename into place. A mismatch deletes the download and exits 1 with `checksum mismatch`. If the download fails and `go` exists, run `go install github.com/dsandor/handoff/cmd/handoff@v<version>` with `GOBIN=<state>/bin` and rename the result. If that fails too, print to stderr: `handoff: could not find or fetch the handoff binary. Build it with "make install" in the handoff repo, or set HANDOFF_BIN to its path.` and exit 1.
  - Any other first argument with nothing found: the same message, exit 1.
  - In `mcp` mode all launcher output goes to stderr; stdout belongs to the protocol.
- `plugin/.mcp.json`: `"command": "${CLAUDE_PLUGIN_ROOT}/bin/handoff"`. Remove the `env` block's hard requirement by keeping the three variables with empty defaults (`${HANDOFF_URL:-}`, `${HANDOFF_TOKEN:-}`, `${HANDOFF_PEER:-}`); the binary treats empty as unset.
- `plugin/hooks/hooks.json`: commands become `"${CLAUDE_PLUGIN_ROOT}/bin/handoff" hook session-start` and `… hook stop` (quoted for paths with spaces).
- `plugin/commands/setup.md`: front matter `description: Set up handoff for this project (local server by default), or join with an invite`, `argument-hint: [invite | invite <name> -url <address>]`, `allowed-tools: Bash("${CLAUDE_PLUGIN_ROOT}/bin/handoff":*)`. Body: if `$ARGUMENTS` starts with the word `invite`, run the launcher with `invite` and the rest; otherwise run it with `setup -agent claude` and the arguments. Show the command's output as is. Then call `handoff_peers`; if the handoff tools are not available, tell the user to run `/mcp` and reconnect `handoff`. Never print a token other than the invite line the binary printed.
- `Makefile` `test` target and `ci.yml` gain `python3 -m unittest discover -s plugin/tests`.

- [ ] **Step 1: Write failing tests** in `test_launcher.py` (`unittest`, `subprocess`, `tempfile`; each test runs the launcher with a clean environment: `HOME` and `HANDOFF_HOME` in a temp dir, `PATH` reduced to a temp dir plus the Python directory):
  - `test_handoff_bin_wins`: `HANDOFF_BIN` points at a script that prints `fake <args>`; `launcher version x` prints `fake version x`.
  - `test_cached_binary_used`: fake at `<state>/bin/handoff-<version>` is run.
  - `test_path_binary_used_and_launcher_skipped`: a symlink to the launcher named `handoff` is first on `PATH` and a fake is second; the fake runs (no infinite loop).
  - `test_old_binary_on_path_skipped`: a fake on `PATH` printing `handoff 0.2.0` is skipped and a cached fake printing the plugin version runs; a fake printing `handoff dev` is accepted.
  - `test_hook_without_binary_is_silent`: `launcher hook stop` exits 0 with empty stdout and stderr.
  - `test_other_without_binary_explains`: `launcher threads` exits 1, stderr contains `make install`.
  - `test_download_and_verify`: a local `http.server` serves a fake binary and a matching `checksums.txt`; `HANDOFF_RELEASE_URL` points at it; `launcher setup` runs the fake and the file now exists in `<state>/bin`.
  - `test_checksum_mismatch_rejected`: wrong checksum; exit 1; stderr contains `checksum mismatch`; nothing left in `<state>/bin`.
  - `test_state_dir_with_space`: `HANDOFF_HOME` containing a space works.
- [ ] **Step 2:** `python3 -m unittest discover -s plugin/tests` fails.
- [ ] **Step 3:** Write the launcher, the command file and the JSON changes. In `main.go`, treat an empty `HANDOFF_*` variable as unset (already true for `Resolve`; confirm `envOr` callers).
- [ ] **Step 4:** Launcher tests pass; `python3 -c 'import json;json.load(open("plugin/.mcp.json"));json.load(open("plugin/hooks/hooks.json"))'` succeeds; `make test` passes.

### Task 9: Release builds, end-to-end check, README

**Files:**
- Create: `.github/workflows/release.yml`
- Modify: `Makefile` (`build`, `install` pass the version), `Dockerfile` (same `-ldflags`), `README.md`
- Create: `internal/setup/e2e_test.go`

**Interfaces:**
- Consumes: everything above.
- `release.yml`: on tags `v*`; `permissions: contents: write`; build `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${GITHUB_REF_NAME#v}"` for `darwin`/`linux` × `amd64`/`arm64` as `handoff_<os>_<arch>`; write `checksums.txt` with `sha256sum`; fail if the tag (minus `v`) differs from `plugin/.claude-plugin/plugin.json`'s `version`; publish with `gh release create`.
- `Makefile`: `VERSION := $(shell python3 -c 'import json;print(json.load(open("plugin/.claude-plugin/plugin.json"))["version"])')`; `build` and `install` add `-ldflags "-X main.version=$(VERSION)"`.
- Bump `plugin/.claude-plugin/plugin.json` `version` to `0.3.0`.
- README: Quick start becomes (1) install the plugin, (2) `/handoff:setup` in each repo, (3) for a coworker, `/handoff:setup invite <name> -url <address they can reach>` and they paste the line. Add `setup` and `invite` to the command tables. Move today's manual server steps under `## Run your own server`, including `handoff invite <name> -tokens-file … -url …`. In Security notes, add that an invite line contains a token and that `-url` is the only thing that opens a local server to other machines. Add the state directory and `.handoff/config.json` to a short "Where things live" list. Until the repo is published with a release, note that the binary must be built locally with `make install`.

- [ ] **Step 1: Write the failing end-to-end test** `TestTwoReposThroughTheCLI` in `e2e_test.go`: build the binary; with a fresh `HANDOFF_HOME` and no `HANDOFF_*` variables, run the binary as a subprocess with `cmd.Dir` set: `setup` in repo A, `setup` in repo B, `send -title T` (stdin body) in A with no `-to` (uses the paired peer), `inbox` in B shows `T`, reply from B with `-reply-to`, `threads` in A shows hop 1. Then kill the server process recorded in `server.json` and run `inbox` in A: it exits 0 (the server came back). Finally `setup -status` in A exits 0 and prints `peer:` followed by B's name.
- [ ] **Step 2:** Run it, fix whatever the earlier tasks left unconnected.
- [ ] **Step 3:** Write `release.yml`, the `Makefile`/`Dockerfile` changes and the README.
- [ ] **Step 4:** `make test` passes. `make build && ./bin/handoff version` prints `handoff 0.3.0`. `cd` to a scratch directory outside the repo with a scratch `HANDOFF_HOME` and run `bin/handoff setup` by hand once to read the summary as a user would; stop that server afterwards.
