# 38 - a pool taken out before it was initialized; a quota refusal for a pool short of replicas

Date: 2026-12-09. The first fixes after the external review of #41-#48 (review 03,
findings 1.1, 2.5 (1) and 2.5 (2)). An independent agent verified each finding and
reproduced it on the fake-client benches. Agreed by Alexander as the first fix
pull request (R1) before `.9`. Both defects are older than part 4: they are in the
released `.8`.

## What

### A pool taken out of the spec before it was initialized (1.1)

A pool was added to a running tenant and its restart had not been issued yet: it
was held (`OrderedReadyWithProbe`, `KESNotReady`), refused by the validation, or
its StatefulSet could not be created. The pool's status entry stays
`PoolNotCreated` or `PoolCreated`. Taking the pool out of `spec.pools` again is the
natural reaction.

With Operator-driven restarts, `checkForPoolDecommission` leaves a removed pool's
status entry for `removePools`, which runs after `syncRestarts`. But the loop that
waits until every pool is initialized walks `status.pools`. It found the removed
pool not initialized, with no expansion going on (`expanding` is set only for
pools in the spec), and returned "Waiting for all pools to initialize" on every
sync. `syncRestarts` and `removePools` were never reached. The tenant was stuck:
no restart of any kind and no other reconciliation past that point. The servers
kept serving.

Now that loop skips the pools of `poolsRemoved`. The sync goes on:

1. `syncRestarts` brings the remaining pools to the template without the pool. That
   is class None when their servers never got its arguments, class Servers
   otherwise.
2. `removePools` deletes the StatefulSet and the status entry.

### A quota refusal for a pool short of replicas (2.5 (1))

The validation dry-runs a pod of every pool. A quota refusal was ignored when
`replacesPodsWithin` found no outdated pod of the pool with more resources than
the new template. For a pool with no outdated pod that was vacuously true:

- a new pool whose pods the quota did not let in;
- one with only some of its pods, all up to date.

So an expansion that does not fit the namespace quota passed the validation. The
old pools were restarted with arguments naming the new pool, and MinIO waits for
the drives of every pool at start-up (`waitForFormatErasure`). **The tenant was
down** until the quota was raised or the pool taken out again.

Now `replacesPodsWithin` also requires the pool to have all its replicas. A pool
short of pods needs room for them: its refusal stands (`Failed`,
`RestartValidationFailed`), and nothing restarts.

### The restart policy of an init container (2.5 (2))

`resourcesWithin` now also requires each container's `restartPolicy` to be the
same. An init container with `restartPolicy: Always` (a native sidecar) counts on
top of the containers, not as their maximum. It is reachable through
`spec.initContainers` of the Tenant.

## Why not the obvious alternatives

- **Remove the status entry at once, as the opt-out path does.** The entry tells
  `removePools` which StatefulSet to delete after the remaining servers run without
  the pool (note 30). Removing it earlier brings back the order problem note 30
  fixed.
- **Treat a removed, uninitialized pool as "expanding".** The expansion path
  assumes the pool stays.
- **Skip the validation dry run for pools without outdated pods** (review 03,
  suggestion 3.1). That would drop exactly the refusal that matters here.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok.
- New tests, each failing on `261673a4` (master before this change):
  - `TestRemoveUninitializedPool` drives the whole `syncHandler` over fake
    clients. That is the bench `syncBench` in `sync_bench_test.go`, written by the
    verifying agent.
    - `PoolCreated` and `PoolNotCreated`: the pool is removed;
    - `PoolInitialized` is the control.
  - `TestValidateRestartQuotaPoolShortOfReplicas`: a new pool with 0 of 2 pods,
    then 1 of 2, is refused; with 2 of 2 it passes.
  - `TestResourcesWithinInitRestartPolicy`.
- The verifying agent's own reproduction tests for 1.1 and 2.5 pass on this change.

## Limits

- The dry run asks for one pod. A quota with room for one pod of a new pool but not
  for all of them still passes. The StatefulSet then creates as many as fit. The
  pool stays uninitialized and can be taken out again (above).
- The roll-back of a pool whose template was already written goes through
  `relabelPods` with the update revision of the old template. Review 03's finding
  2.3 is fixed in the next pull request (R2).
