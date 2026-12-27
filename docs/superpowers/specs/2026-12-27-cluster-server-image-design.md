# A published server image for a shared cluster

Date: 2026-12-27
Status: approved and built

## Intent

Today the easy path is a local server on one developer's machine, and other
developers connect to that machine. The owner wants a team to be able to put
the server in a Kubernetes cluster instead, so that every developer connects
to one shared server and nobody's laptop has to be reachable.

This is optional. The default `/handoff:setup` flow (local server, starts
itself) does not change.

## What exists

- `Dockerfile`: builds `handoff` and runs `handoff serve` on 8787 from
  `gcr.io/distroless/static:nonroot`, data at `/data/handoffs.json`.
- `make docker` and a short "Or with Docker" block in the README.
- The image is not published anywhere. The release workflow publishes
  binaries only.
- `handoff serve` refuses to start without at least one token, so the
  container needs a hand-written tokens file mounted in.
- `handoff invite <name> -tokens-file F -url U` adds a name to a tokens file
  and prints the invite line. It needs write access to the file and takes the
  address on the command line every time.
- The server re-reads its tokens file when the file changes, without a
  restart (`internal/server/server.go`, `reload`).
- The server keeps tasks in one JSON file and tracks waiting agents in
  memory.

## Goals

- A developer can deploy the server to a cluster without cloning the repo or
  building anything: download a manifest from the release, set the server's
  address in it, apply it. The image is pulled from a registry.
- Two supported ways to manage tokens, both documented, the team picks one:
  - **Volume tokens (A):** the tokens file lives on the data volume and is
    managed with `handoff invite` inside the pod.
  - **Secret tokens (B):** the tokens file is a Kubernetes Secret mounted
    read-only, managed the way the team manages its other Secrets.
- Adding a developer ends with the usual `/handoff:setup handoff1.…` line:
  one command with volume tokens, one command plus a Secret update with
  Secret tokens.
- A developer's access can be taken away again in either mode.
- The existing `docker run` invocation in the README keeps working.

## Non-goals

- A Helm chart. The owner ruled it out.
- More than one replica, or any high-availability setup.
- TLS inside the server. It stays plain HTTP behind an Ingress.
- Any change to `/handoff:setup`, the plugin, or the local server.
- Deploying to any particular cluster as part of this work.

## Anti-goals

- A token appearing in container logs.
- An image that can start with no authentication at all.
- Manifests that allow two pods to write the same data file.

## Constraints

- One replica only. The manifests use `replicas: 1` with
  `strategy: Recreate`, and the claim is `ReadWriteOnce`.
- The image stays distroless and non-root (uid 65532). There is no shell, so
  everything an admin does in the pod is a `handoff` subcommand run with
  `kubectl exec`.
- A Secret mounted with `subPath` is never updated by Kubernetes, so the
  Secret-tokens manifest mounts the whole Secret as a directory. That keeps
  the server's existing reload working when the Secret changes (about a
  minute after the change).
- The release tag must match the plugin version (existing release check).

## Approaches

Considered for how developers get added once the server is in a cluster:

- **A. Tokens on the data volume.** The container creates the file on first
  start; `kubectl exec … handoff invite <name>` adds people. Fewest steps,
  nothing to prepare. Tokens are not in a Secret and not under GitOps.
- **B. Tokens in a Secret, mounted read-only.** Fits teams that keep
  credentials in Secrets (sealed-secrets, external-secrets). `handoff invite`
  cannot write the file, so it needs a mode that produces the Secret line and
  the invite without writing.
- **C. Helm chart.** Too much to maintain for one Deployment, one Service and
  one claim.

The owner chose **A and B both, not C**.

## Design

### Image

- Published by the release workflow to `ghcr.io/dsandor/handoff`, tagged
  with the version (`0.5.0`) and `latest`, for `linux/amd64` and
  `linux/arm64`.
- The Dockerfile cross-compiles with Go (`--platform=$BUILDPLATFORM` on the
  build stage, `GOOS`/`GOARCH` from `TARGETOS`/`TARGETARCH`) so the arm64
  image does not need emulation.
- Image defaults:
  - `HANDOFF_DATA=/data/handoffs.json` (as now)
  - `HANDOFF_TOKENS_FILE=/data/tokens.txt`
  - `HANDOFF_INIT_TOKENS=1`
- CI builds the image on pull requests without pushing, so a broken
  Dockerfile is caught before a release.

### Server and CLI changes

1. **First-start tokens.** `handoff serve -init-tokens` (env
   `HANDOFF_INIT_TOKENS`): if the tokens file does not exist, create it with
   mode `0600` and one line, `human=<new token>`, then start. If the file
   exists it is left alone. The log says the file was created and names the
   command that shows the token; it does not print the token. Without the
   flag, behavior is as today.
2. **Show a token.** `handoff token -name <name> [-tokens-file F]` prints
   that name's existing token from the tokens file (default
   `HANDOFF_TOKENS_FILE`). This is how the operator gets the `human` token
   for the dashboard in an image with no shell. Plain `handoff token` still
   generates a new one.
3. **Invite defaults from the environment.** `handoff invite` takes its
   `-tokens-file` default from `HANDOFF_TOKENS_FILE` and its `-url` default
   from a new `HANDOFF_PUBLIC_URL`. With both set in the pod,
   `handoff invite web` is the whole command. It must work in the container,
   where there is no project directory and no `.handoff/config.json`.
4. **Invite without writing.** `handoff invite <name> -offline`:
   - If the tokens file is readable and already has the name, print the
     invite for the existing token and say no Secret change is needed.
   - Otherwise generate a token, print the line to add to the Secret
     (`web=<token>`) and the invite line, and say the invite works once the
     Secret is updated.
   - It never writes a file. It can be run in the pod or on an admin's
     machine with `-url`.
   - Without `-offline`, an invite against a file it cannot write fails with
     a message that names `-offline`.

5. **Revoke.** `handoff revoke <name> [-tokens-file F]` removes that name's
   line from the tokens file (default `HANDOFF_TOKENS_FILE`), under the same
   file lock `invite` uses. The running server drops the token on its next
   reload. It refuses to remove the last remaining name, because the server
   will not load an empty file. Rotating a token is revoke, then invite
   again. The image has no shell or editor, so without this a volume-tokens
   team could not remove anyone. With Secret tokens, the admin removes the
   line from the Secret instead; `revoke` against a read-only file says so.

### Manifests

Plain YAML in `deploy/k8s/`, no kustomize, no chart:

- `handoff.yaml` — volume tokens (A): Namespace, PersistentVolumeClaim,
  Deployment, Service.
- `handoff-secret-tokens.yaml` — Secret tokens (B): the same, plus the
  Secret mounted at `/tokens`, `HANDOFF_TOKENS_FILE=/tokens/tokens.txt`, and
  `HANDOFF_INIT_TOKENS` off. The Secret itself is not in the file; the README
  gives the command that creates it.
- `ingress.example.yaml` — a generic `networking.k8s.io/v1` Ingress with TLS
  and a placeholder host, not tied to one controller. Agents hold a request
  open for up to 10 minutes while waiting, so the file carries a comment
  saying the proxy must allow idle requests of at least 600 seconds, with
  the ingress-nginx timeout annotations included as commented lines.

The manifests pin the image to the release version
(`ghcr.io/dsandor/handoff:0.5.0`), not `latest`, so a pod restart never
changes the server version. The release workflow fails if the tag in the
manifests does not match the plugin version, and attaches the three files to
the GitHub release. The README links to them there.

Both Deployments: one replica, `Recreate`, readiness and liveness on
`/healthz`, `runAsNonRoot`, `fsGroup: 65532` so the volume is writable,
read-only root filesystem, no privilege escalation, modest resource
requests, and `HANDOFF_PUBLIC_URL` as a placeholder the admin edits.

### What an admin does

Volume tokens:

```
# download handoff.yaml from the release, set HANDOFF_PUBLIC_URL in it
kubectl apply -f handoff.yaml
kubectl -n handoff exec deploy/handoff -- /handoff token -name human
kubectl -n handoff exec deploy/handoff -- /handoff invite web
kubectl -n handoff exec deploy/handoff -- /handoff revoke web
```

Secret tokens:

```
printf 'human=%s\n' "$(openssl rand -hex 24)" > tokens.txt
kubectl -n handoff create secret generic handoff-tokens --from-file=tokens.txt
kubectl apply -f handoff-secret-tokens.yaml
kubectl -n handoff exec deploy/handoff -- /handoff invite web -offline
# add the printed web=<token> line to the Secret, then send the invite
```

The README shows the plain `kubectl` way to add a line to the Secret. Teams
using sealed-secrets or similar add the line their own way.

### Documentation

- README: a "Deploy to Kubernetes (optional)" section under "Run your own
  server" covering both modes, the single-replica limit, TLS through the
  Ingress, and that every token holder can read every task.
- The existing Docker block switches to the published image and keeps the
  build-it-yourself command as the alternative.
- Command and flag tables pick up the new flags and `HANDOFF_PUBLIC_URL`.

## Calls made by the designer (not decided by the owner)

- Registry: GHCR under the repo's owner. The package starts private; the
  owner has to make it public once in GitHub's package settings.
- Version: this ships as 0.5.0.
- Two self-contained manifest files rather than a base plus an overlay,
  because they are short and easier to read whole.
- A separate `handoff` namespace in the manifests.
- `-offline` is explicit rather than a silent fallback when the file is
  read-only, so an admin always knows whether a file was changed.
- The first-start file contains only `human`. Agents are added by invite.
- A new `handoff revoke` command, added after review: the image has no
  shell, so volume-tokens mode had no way to remove a developer.
- The Ingress example is generic, with the long-wait timeout requirement
  documented and ingress-nginx annotations as comments.
- Manifests pin the release version, are checked against the plugin version
  at release, and are attached to the release.
- Secret-tokens mode takes two steps to add a developer; the goal was
  reworded to say so.

## Changed during the build

- `handoff revoke human` is refused, because the operator cannot be invited
  back. `handoff token -name human -rotate` replaces the operator token.
- `HANDOFF_PUBLIC_URL` stands in for `-url` only with a tokens file or
  `-offline`. Opening a machine's own local server still needs an explicit
  `-url`.
- The release workflow publishes the image before it creates the release,
  and uses the runner's `docker` CLI instead of third-party actions.
- Health-check requests are not logged, and a tokens line with no `=` is
  reported by position so a token cannot reach the log.

## Left to the builder

- Flag and message wording, test layout, and how the invite code is split to
  work without a project directory.
- Resource numbers, probe timings and the claim size in the manifests.
- The exact buildx steps in the workflows.

## Verification

- Go tests for: first-start tokens (created once, `0600`, not logged, left
  alone when present), `token -name`, invite defaults from the environment,
  `-offline` in both cases, the read-only failure message, and `revoke`
  (removes the line, refuses the last name, server stops accepting the
  token).
- Build the image locally, run it with an empty volume, show the `human`
  token, create an invite, and join with it from a scratch project.
- Run it again with a read-only tokens file and `-offline`.
- `kubectl apply --dry-run=client` on each manifest.
- `make test` passes.
