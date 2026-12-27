# Cluster Server Image Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Publish a server image and Kubernetes manifests so a team can run one shared handoff server in a cluster, with tokens on the data volume or in a Secret.

**Architecture:** Token-file operations (create on first start, look up, add, remove) live in `internal/localserver` next to the existing `AddToken`. `internal/setup/invite.go` gains an offline path and stops needing a project directory when a tokens file is given. `cmd/handoff/main.go` wires flags and environment defaults. The image, manifests and workflows are configuration on top.

**Tech Stack:** Go 1.24 standard library, Docker buildx, GitHub Actions, plain Kubernetes YAML.

**Spec:** `docs/superpowers/specs/2026-12-27-cluster-server-image-design.md`

## Global Constraints

- Version becomes `0.5.0` in `plugin/.claude-plugin/plugin.json`, `internal/mcp/mcp.go` and the image tag in both manifests.
- Image: `ghcr.io/dsandor/handoff`, `linux/amd64` and `linux/arm64`, distroless non-root (uid 65532).
- Image env defaults: `HANDOFF_DATA=/data/handoffs.json`, `HANDOFF_TOKENS_FILE=/data/tokens.txt`, `HANDOFF_INIT_TOKENS=1`.
- New env var for the public address: `HANDOFF_PUBLIC_URL`.
- No token is ever written to a log.
- Manifests: `replicas: 1`, `strategy: Recreate`, `ReadWriteOnce` claim, namespace `handoff`, Secret mounted as a directory (no `subPath`).
- No Helm, no kustomize. `/handoff:setup`, the plugin and the local server do not change behavior.
- Tokens files are created with mode `0600`.

## Review Focus

- `HANDOFF_INIT_TOKENS=1` with a tokens file that already exists (including an empty one): the file is not replaced.
- `handoff invite` in a container: no project directory, no `.handoff/config.json`, working directory `/`. It must still print an invite.
- `invite` or `revoke` against a read-only tokens file: a clear message naming `-offline` (invite) or the Secret (revoke), not a raw permission error.
- `revoke` of the only remaining name: refused, file unchanged.
- `revoke` of a name that is a prefix of another (`web` vs `web2`) or sits beside comments and blank lines: only the exact name's line goes; everything else is kept byte for byte.

---

### Task 1: Token file operations

**Files:**
- Modify: `internal/localserver/localserver.go`
- Test: `internal/localserver/localserver_test.go`

**Interfaces:**
- Produces:
  - `func InitTokens(tokensFile string) (created bool, err error)` — if the file does not exist, creates parent-less file with mode `0600` containing `human=<48 hex chars>\n` and returns true. An existing file (even empty) is untouched and returns false.
  - `func RemoveToken(tokensFile, name string) error` — removes the line for exactly `name` under the same flock as `AddToken`, keeping all other lines as they were.
  - `var ErrLastToken = errors.New("that is the only name in the tokens file; the server needs at least one")`
  - `var ErrNoSuchName = errors.New("no such name in the tokens file")`
  - `func NewToken() (string, error)` — 24 random bytes, hex. `AddToken` uses it.
- Consumes: existing `parseTokens`, `LookupToken`, `AddToken`.

- [ ] **Step 1:** Write failing tests: `TestInitTokensCreatesOnce` (mode `0600`, one `human` line, second call returns false and leaves the bytes alone, empty existing file untouched), `TestRemoveToken` (file `# c\nweb=a\n\nweb2=b\nhuman=c\n`, remove `web` → `# c\n\nweb2=b\nhuman=c\n`), `TestRemoveTokenLast` (`ErrLastToken`, file unchanged), `TestRemoveTokenUnknown` (`ErrNoSuchName`).
- [ ] **Step 2:** `go test ./internal/localserver/` fails on undefined names.
- [ ] **Step 3:** Implement. `InitTokens` uses `O_CREATE|O_EXCL`. `RemoveToken` rewrites in place (truncate and write while holding the lock) so a read-only mount returns the OS error unchanged.
- [ ] **Step 4:** Tests pass.
- [ ] **Step 5:** Commit.

### Task 2: Invite in a container and offline

**Files:**
- Modify: `internal/setup/invite.go`
- Test: `internal/setup/invite_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `InviteOptions` gains `Offline bool`.
  - `type InviteResult struct { Line string; SecretLine string; Existing bool }` — `Line` is the `handoff1.…` invite; `SecretLine` is `name=token` and is set only when offline generated a new token; `Existing` is true when offline found the name already in the file.
  - `func CreateInvite(o InviteOptions) (InviteResult, error)` (return type changes; update the caller and existing tests).
  - `func Revoke(tokensFile, name string) error` — wraps `localserver.RemoveToken`; a permission or read-only-filesystem error becomes "the tokens file is read-only; remove the %q line from the Secret instead".

Behavior:
- `Offline` requires `URL`; `TokensFile` is optional. If the file is readable and has the name: `Existing`, no `SecretLine`. Otherwise new token, `SecretLine` set. Never opens a file for writing.
- With `TokensFile` and not offline: a permission or read-only error from `AddToken` becomes "the tokens file is read-only; rerun with -offline to print the line to add to the Secret".
- When `TokensFile` is set or `Offline` is true, a failure to resolve the project directory or load its config is ignored (no `Peer` in the invite).

- [ ] **Step 1:** Failing tests: `TestInviteOfflineNewName` (file mode `0400` with `human=x`; result has `SecretLine` `web=<token>`, decoded invite carries the same token and the URL, file bytes unchanged), `TestInviteOfflineExistingName` (`Existing`, token equals the file's), `TestInviteOfflineNoFile` (no `TokensFile`, works), `TestInviteOfflineNeedsURL`, `TestInviteReadOnlyNamesOffline` (skip when running as root), `TestRevoke`, `TestRevokeReadOnly`.
- [ ] **Step 2:** They fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/setup/` passes.
- [ ] **Step 5:** Commit.

### Task 3: CLI wiring

**Files:**
- Modify: `cmd/handoff/main.go`
- Test: `internal/setup/e2e_test.go` (it already drives the built binary)

**Interfaces:**
- Consumes: Tasks 1 and 2.

Commands:
- `handoff serve -init-tokens` (default from `HANDOFF_INIT_TOKENS`, truthy per `strconv.ParseBool`): requires `-tokens-file`; calls `InitTokens` before reading the file; when created, logs `created tokens file <path> with an operator token; show it with: handoff token -name human`.
- `handoff token -name <name> [-tokens-file F]` (default `HANDOFF_TOKENS_FILE`): prints the token; unknown name exits 1 with a message. No flags: unchanged.
- `handoff invite`: `-tokens-file` defaults to `HANDOFF_TOKENS_FILE`, `-url` to `HANDOFF_PUBLIC_URL`, new `-offline`. Offline with a new token prints the Secret line first under "Add this line to the tokens Secret:", then the invite, then "The invite works once the Secret is updated." Offline with an existing name prints "… is already in the tokens file; no Secret change is needed."
- `handoff revoke <name> [-tokens-file F]`: prints `revoked <name>`. Add to `usage`.

- [ ] **Step 1:** Failing test `TestClusterServerThroughTheCLI`: start `serve -init-tokens -tokens-file <tmp>/tokens.txt -data "" -addr 127.0.0.1:<free port>` with working directory `/`-like empty temp dir; assert the log has no token; `token -name human` matches the file; `invite web` with `HANDOFF_TOKENS_FILE` and `HANDOFF_PUBLIC_URL` set prints a `handoff1.` line whose token gets `200` from `/v1/whoami`; `revoke web` then `/v1/whoami` returns `401` within 3 seconds; `revoke human` exits non-zero; `invite api -offline` leaves the file unchanged and prints `api=`.
- [ ] **Step 2:** It fails.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `make test` passes.
- [ ] **Step 5:** Commit.

### Task 4: Image, manifests, workflows, version

**Files:**
- Modify: `Dockerfile`, `Makefile`, `.github/workflows/ci.yml`, `.github/workflows/release.yml`, `plugin/.claude-plugin/plugin.json`, `internal/mcp/mcp.go`
- Create: `deploy/k8s/handoff.yaml`, `deploy/k8s/handoff-secret-tokens.yaml`, `deploy/k8s/ingress.example.yaml`

- [ ] **Step 1:** Dockerfile: `FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build`, `ARG TARGETOS TARGETARCH`, build with `GOOS`/`GOARCH`; create `/data` owned by 65532 in the build stage and `COPY --chown=65532:65532` it so a fresh named volume is writable; add the two new env defaults.
- [ ] **Step 2:** Manifests per the spec. Both: container port 8787, probes on `/healthz`, `runAsNonRoot`, `runAsUser`/`fsGroup` 65532, `readOnlyRootFilesystem`, `allowPrivilegeEscalation: false`, capabilities dropped, `HANDOFF_PUBLIC_URL: https://handoff.example.internal`, image `ghcr.io/dsandor/handoff:0.5.0`. Secret variant: Secret `handoff-tokens` mounted at `/tokens` read-only, `HANDOFF_TOKENS_FILE=/tokens/tokens.txt`, `HANDOFF_INIT_TOKENS=0`. Ingress example: generic, TLS, comment on the 600-second requirement, ingress-nginx `proxy-read-timeout`/`proxy-send-timeout` annotations commented out.
- [ ] **Step 3:** Version to `0.5.0`. Add a `make test` check (Python one-liner, as the Makefile already does) that every `ghcr.io/dsandor/handoff:` tag in `deploy/k8s/` equals the plugin version; the same check runs in `ci.yml` and `release.yml`.
- [ ] **Step 4:** `ci.yml`: build the image without pushing. `release.yml`: `packages: write`, log in to GHCR with `GITHUB_TOKEN`, buildx multi-arch push of `:<version>` and `:latest`, attach `deploy/k8s/*.yaml` to the release.
- [ ] **Step 5:** Verify: `make test`; `kubectl apply --dry-run=client -f` each manifest; if Docker is running, build the image, run it with an empty volume, `docker exec` `token -name human`, `invite web`, `revoke web`, and run once with a read-only tokens file and `invite web -offline`.
- [ ] **Step 6:** Commit.

### Task 5: README

**Files:**
- Modify: `README.md`, `docs/diagrams/README.md` only if it states something now false

- [ ] **Step 1:** Command table: add `handoff revoke`, extend `handoff token`. Docker block: published image first, build-it-yourself second. New "Deploy to Kubernetes (optional)" section under "Run your own server": both modes with the commands from the spec, how to add a line to the Secret with plain `kubectl`, single replica, TLS and the 600-second proxy timeout, making the GHCR package public is not a reader concern and is left out. Security notes: revoke replaces "edit the tokens file" where the file is in a container. Mention `HANDOFF_PUBLIC_URL`.
- [ ] **Step 2:** Every command shown in the README has been run or dry-run in Task 4.
- [ ] **Step 3:** Commit.
