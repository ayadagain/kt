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
- `n` switch namespace, `c` switch context

## Install

Grab a binary from the [latest release](../../releases/tag/latest) (built on every push to
`main`), or build it:

```
go build -o kt .
```

Requires `kubectl` on your `PATH`. Secret copy uses `pbcopy` (macOS).

## Notes

- Link detection is static: it reads workload env vars. Links resolved from a gateway-style
  variable name (e.g. `PAYMENTS_API_HOST=gateway`) are guesses and are marked "inferred".
- Tests that talk to a cluster only run with `KT_LIVE=1`.
