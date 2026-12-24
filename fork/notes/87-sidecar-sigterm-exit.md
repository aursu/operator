# 87 - The sidecar exits 0 on SIGTERM

Date: 2026-12-24. Backlog row "#74 sidecar exit" (found in the evidence of
issue #74, 2026-12-16).

## Problem

The sidecar installed no signal handler (`StartSideCar`,
`sidecar/pkg/sidecar/sidecar_utils.go`). When a MinIO pod is deleted, the
kubelet sends SIGTERM to each container; Go's default action ends the
sidecar with signal status, which Kubernetes reports as the container's
reason `Error`, so every deleted MinIO pod ended in phase `Failed`. Nothing
else depended on it: the timing of the deletion was the same.

The same function had a second defect: a server that stopped on its own
closed the stop channel, and the deferred `close` then closed it again, so
the sidecar panicked instead of reporting the server's error.

## Change

- `StartSideCar` runs the three servers (bucket DNS webhook, probes, sidecar
  API) through `serveUntilDone` under `signal.NotifyContext` for SIGTERM and
  interrupt. On the signal it shuts them down, at most 5 seconds
  (`sidecarShutdownTimeout`), logs "Sidecar stopped" and returns, so the
  process exits 0.
- A server that stops on its own shuts the others down and is returned as
  an error: `klog.Fatal` logs it and the sidecar exits non-zero, as it should.
- Tests (`sidecar_utils_test.go`): a stop shuts every server down and
  returns nil; a server on a taken address returns its error.

The MinIO container is not involved: it gets its own SIGTERM, and the
sidecar does not wait for it.

## Why not the obvious alternative

Exiting at once on the signal (`os.Exit(0)` in a handler) would cut off a
probe or a DNS lookup in flight. `Shutdown` lets them finish, and 5 seconds
stay well inside the pod's default 30-second grace period.

## Checked

On the build host, in the sidecar module (`sidecar/`, its own `go.mod`):
`go build ./...`, `go vet ./...`, `go test -race -count=3 ./...`;
golangci-lint v2.15.0: 0 issues; the root module builds and tests as before.
