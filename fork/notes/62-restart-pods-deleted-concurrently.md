# 62 - the pods of an all-at-once restart are deleted concurrently

Date: 2026-12-17. Issue #74, finding 1.

## Problem

A restart of the class Servers (or ServersImage when a pod cannot be patched)
deletes every outdated pod "at once" (`restartAllServers`). It sent the deletes
one after another, each waiting for the API server's answer
(`deleteRestartPod`). On the 7-server tenant of #74 the last delete went out
0.75-1.9 s after the first, and 5.7 s after it while the API server was slow
(p99 of pod writes about 4 s). The servers deleted first stayed down that much
longer: the window of the restart starts with the first delete and ends with
the last server back.

Most of the #74 window was elsewhere (TopoLVM unmounts the volumes of a node one
after another under one lock, 10-20 s each). This part is the Operator's own.

## Change

`deleteRestartPods` sends the deletes concurrently, one goroutine per pod, and
waits for all of them (`restarts.go`). A pod that cannot be deleted does not
hold back the others; the errors are returned together (`errors.Join`), and the
deletion of a failed pod is not expected (`ForgetDeletion`, as before).

The Operator's client keeps client-go's default rate limit (QPS 5, burst 10;
`controller.go` sets none). As many deletes go out at once as the limiter has
tokens, up to ten; the rest wait for it, at five a second, no slower than one
after another.

`sync_modes_test.go` writes each run of pod deletes in name order: they come in
no fixed order now.

## Why not the obvious alternatives

- **`DeleteCollection` with the tenant's selector.** No UID precondition per
  pod, so a pod created again in the meantime would be deleted too, and it
  would also take the pods that are not outdated.
- **Raise the client's QPS and burst.** It changes every call the Operator
  makes, not only this one; ten concurrent deletes cover a tenant of up to ten
  servers per restart, and the limiter is no slower than before for more.
- **Leave it.** The gain is seconds, but it is the only part of the window the
  Operator controls, and the change is a dozen lines.

## Tests

`restarts_delete_test.go`:
- `TestDeleteRestartPodsConcurrently`: the client passes a pod delete on only
  once all four have arrived, and fails it after a timeout. Sent one after
  another (the change reverted), every delete but the last fails "sent alone".
- `TestDeleteRestartPodsOneFails`: the API refuses one of three pods; the other
  two are deleted, the error is the refusal, and only their deletions are
  expected.

`go test -race -count=5 ./pkg/controller/` is green on the build host.
