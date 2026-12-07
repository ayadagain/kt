# Changelog

## Unreleased

## v0.1.1 - 2026-12-07

### Changed

- Release automation: the Homebrew tap is now updated by CI on version tags. No behaviour change in `kt`.

## v0.1.0 - 2026-12-07

### Features

- **Browse** deployments, statefulsets, pods, services and secrets with live status. Rollouts show as "(updating)" and pods show states like `ImagePullBackOff` and restart counts.
- **Search** (`/`) across names and status text. Several words must all match, so `api crash` narrows quickly.
- **Actions**: restart (`r`), scale (`s`), delete pod (`D`), shell into a pod or workload (`x`) and describe (`d`). Anything destructive asks for confirmation and names the context and namespace.
- **Logs** (`l`) for a pod, deployment, statefulset or service. Every replica is followed individually, pods created later (rollouts, scale-ups) are picked up automatically, and lines are tagged with their pod. `t` changes the time window, `f` follows, `w` wraps, `c` clears.
- **Linked logs** (`L`): detects connected services from workload env vars, in both directions, and lets you choose which to include.
  - Ambiguous matches are shown as "pick one" choices; nothing is pre-selected and you can click or press space.
  - Logs from all chosen services are merged and sorted by timestamp, with the service name on each line.
  - `m` switches to a split grid that fits as many services as the terminal allows, with paging beyond that.
  - `tab` or `1`-`9` shows a single service, `0` returns to all, `c` clears.
- **Secrets**: values stay hidden until revealed, `c` copies a value, and `N` creates a new secret after checking you have permission. Values are sent to kubectl over stdin, never as arguments.
- **Port-forward** (`f`) to the Service behind a pod or workload (not the pod itself), with a manager (`p`) to stop forwards.
- **Namespace and context** pickers (`n`, `c`). Switching never changes your global kubeconfig.
- `kt --version`, and prebuilt binaries for macOS and Linux (arm64 and amd64) built by CI.

### Fixed

- Crash when pressing a navigation key then `x` on the port-forwards screen with no active forwards.
- Search results never applying in lists and pickers.
- Pickers showing "Nothing matched" until you typed something.

### Known limitations

- Link detection is static: it reads env vars only (not ConfigMaps). Links resolved from a gateway-style variable name (e.g. `PAYMENTS_API_HOST=gateway`) are guesses and are marked "inferred".
- Secret copy uses `pbcopy` (macOS).
- A pod stream that drops because of a network error, rather than the pod ending, is not reattached. `t` restarts all streams.
