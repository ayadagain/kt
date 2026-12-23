# kt

A small terminal UI for day-to-day Kubernetes chores. It shells out to `kubectl`,
so it uses your existing kubeconfig and auth, and it never changes your global
context (every call passes `--context` and `-n` explicitly).

```
kt [-n namespace] [--context name] [--version]
```

## What it does

- Browse deployments, statefulsets, pods, services and secrets (`1`-`5` / `tab`), with live status
- `/` search across name and status (several words must all match)
- `r` restart, `s` scale, `D` delete pod (all confirm first), `x` shell, `d`/`enter` describe
- `l` logs (all replicas, new pods picked up automatically), `c` clear, `t` time window
- `L` **linked logs**: detects connected services from env vars, lets you pick which to include,
  and streams them merged by timestamp (`m` for split grid, `tab`/`1`-`9` for one service)
- Secrets: values hidden until revealed, `c` copies, `N` creates a new secret if you're allowed to
- `f` port-forward the service behind a pod/workload, `p` manage forwards
- `e` **`.env` export**: exports env vars from a deployment, statefulset, pod, or service (`env`
  and `envFrom`, resolving ConfigMaps, Secrets, `fieldRef`/`resourceFieldRef`, and `$(VAR)`
  expansion) to a `.env` file (`0600`). Prompts for the container when there are multiple, defaults
  to `./<name>.env`, and confirms before overwriting
- `n` switch namespace, `c` switch context

## Install

**Homebrew** (private tap; you need access to the `kt` and `homebrew-tap` repos and a `gh auth login`):

```
brew tap ayadagain/tap
brew install ayadagain/tap/kt
brew upgrade kt        # later
```

Homebrew picks up your GitHub token from `gh` automatically (or set `HOMEBREW_GITHUB_API_TOKEN`).

**Binary**: every push to `main` refreshes the [`latest`](../../releases/tag/latest) prerelease,
and tagged versions are under [releases](../../releases):

```
gh release download latest --repo ayadagain/kt -p 'kt_darwin_arm64.tar.gz'
```

**From source**: `go build -o kt .`

Requires `kubectl` on your `PATH`. Secret copy uses `pbcopy` (macOS).

## Releasing

1. Add a `## vX.Y.Z - <date>` section to `CHANGELOG.md`, commit, push to `main`.
2. Run `./release.sh vX.Y.Z`. It tags and pushes; CI builds the release and its `tap` job
   rewrites the formula in `ayadagain/homebrew-tap` (checksums and asset URLs included).

The `tap` job needs a repo secret `TAP_TOKEN`: a fine-grained PAT limited to
`ayadagain/homebrew-tap` with Contents: read & write. Without it the job only warns, and you
can run `./tap.sh vX.Y.Z` yourself.

## Notes

- Link detection is static: it reads workload env vars. Links resolved from a gateway-style
  variable name (e.g. `PAYMENTS_API_HOST=gateway`) are guesses and are marked "inferred".
- `.env` export reads Kubernetes specs (not `kubectl exec`), so it works on distroless images and
  scaled-to-zero workloads, and omits image-baked `ENV` defaults. Unresolved references (e.g.
  forbidden Secrets or pod-only `fieldRef`s on a workload) and binary secret values are noted as
  comments in the file instead of failing the export.
- Tests that talk to a cluster only run with `KT_LIVE=1`.
