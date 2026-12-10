# 48 - syncHandler split by restart mode, and how the split was shown to change nothing

Date: 2026-12-10. Leftover L6 of review 02, the second half (L6b). Agreed by
Alexander for `.9`, with the split shown before any code.

## Why

`syncHandler` in `pkg/controller/main-controller.go` is the reconcile of a Tenant.
It had grown to 770 lines. Since note 22 the Operator has two restart modes, and
the function branched on `restartsByOperator` in six places:

| Place | With Operator-driven restarts (the default) | With `v1.min.io/restarts: statefulset` |
|---|---|---|
| a pool added to an initialized tenant | waits for the restart (`expanding`, note 28) | MinIO restarted in process through a pod of an initialized pool |
| pools on different images | a restart in progress | refused (`StatusInconsistentMinIOVersions`) |
| an image change | a restart like any other | written to the StatefulSets when MinIO is healthy |
| a template that differs | written by `syncRestarts`, after validation | written here |
| a new system configuration | (nothing, note 44) | the pool's pods deleted |
| after the pools | `syncRestarts`, then `poolsInitialized`, `removePools` | `clearRestartStatus` |

To read what one mode does, a reader had to walk all 770 lines and skip the other
mode's branches.

## What changed

```
syncHandler                           252 lines: the order of the steps
  │  shared steps as before           load, credentials, decommission, validation,
  │                                   configuration, certificates, services, KES
  ├─ s := &tenantSync{...}            the state one sync carries from step to step
  ├─ mode := c.restartModeFor(tenant) operatorRestarts | statefulSetRestarts
  ├─ c.ensurePools(s)                 status entries and StatefulSets of the pools
  ├─ c.initializePools(s, mode)       mode.newPool for a pool added to an initialized tenant
  ├─ c.waitForPools(s)                every pool initialized; WaitingOnReady
  ├─ mode.beforeUpdate(s)             statefulset: the image guard and the image update
  ├─ c.updatePools(s, mode)           shared loop + mode.writeTemplate, mode.restartForConfig
  ├─ mode.afterUpdate(s)              operator: syncRestarts, poolsInitialized, removePools;
  │                                   statefulset: clearRestartStatus
  └─ c.provision(s)                   configuration GC, PVCs, Prometheus, health, users, buckets
```

- `pkg/controller/tenant_sync.go`: `tenantSync` and the shared steps.
- `pkg/controller/restart_mode.go`: the interface `restartMode`, chosen once per
  sync, and its two implementations. Each mode's code can be read in one place.
- A step returns `nil` to go on, or the result the sync ends with (`stopWith`).

The code of every step and every mode method is the code `syncHandler` had in its
place. The first refactoring commit moves it line for line: all 393 removed
non-blank lines reappear, in order, in `tenant_sync.go`, the only edit being
`return WrapResult(` read as `return stopWith(`. To keep the lines as they were,
a step copies the state into the local names that code used (`tenant`, `key`,
`tenantConfig`, ...) and puts the tenant it last read or wrote back when it
returns. The second commit replaces the six branches by the mode's methods.

`WaitingOnReady` stays a shared step although only the StatefulSet mode sets it: a
tenant switched to Operator-driven restarts in the middle of an in-process restart
can still carry it, and today it is cleared in both modes.

## How it was shown to change nothing

Before this change only one test called `syncHandler` at all
(`TestRemoveUninitializedPool`), in one mode. A refactoring of 550 lines needs more
than that, so the first commit is a characterization test, `TestSyncModes`
(`sync_modes_test.go`), run on master's code before anything moved.

It runs `syncHandler` through nine scenarios in each mode: a new tenant; an image
change, with MinIO healthy and not; a change of the environment and of the
resources; a pool added, with MinIO healthy and not, and with a new image; the
restart mode switched. For every sync it writes a trace: the result, every call to
the API in order, every event, and after each phase the state (the tenant status,
the StatefulSets, the pods). The traces are compared with golden files in
`testdata/sync-modes`, 18 files, about 3,000 lines. After each refactoring commit
the traces were identical, byte for byte.

A trace is only worth as much as the paths it reaches. The first traces stopped
early, and each stop was the bench, not the Operator. The bench now plays the parts
of a cluster the Operator waits for:

| The Operator waited for | Because the fake clientset | The bench now |
|---|---|---|
| `observedGeneration` to reach `generation` | never sets a generation or a status | raises the generation when a StatefulSet's spec changes, and observes it at once |
| the pods of a revision | has no StatefulSet controller | writes a ControllerRevision of each template, sets the update revision, creates the missing pods on it |
| the pod informer to see a deletion (`restartExpectations`) | runs no informer | reports every pod gone from the API (`observePodDeletion`); a pod made again gets a new UID |
| the pre-pull pods to pull | runs no kubelet | ends each pre-pull pod as pulled, and restarts a container whose image was changed in place |
| a MinIO that answers | has no network | sends every connection to a local server answering 200, or 500 for "unhealthy" (the admin client does not retry a 500, so no test waits for its backoff) |

Two of the bench's defects looked like Operator defects at first:

- **A second restart after an expansion.** The first complete trace of "pool added"
  restarted the new pool's servers once more after `PoolInitialized`. The cause:
  the fake clientset gives no object a UID, `metav1.IsControlledBy` compares UIDs,
  and so every pod looked owned by every StatefulSet; pods of one pool were
  relabelled with the other pool's revision. With UIDs, as the API server gives
  them, the expansion restarts once.
- **Writes that are dry runs.** The fake clientset stores a dry-run create or
  update as if it were real; the restart validation's dry-run pod would then exist.
  The bench answers dry runs without storing them, as the API server does.

The bench runs all 18 scenarios in under 0.2 s and gives the same traces on every
run (checked with two regenerations and `-count=5`).

**Added after the merge (review 08, item 2.4 a).** The fake clientset records a
`DeleteCollection` but deletes nothing, so the pre-pull pods the Operator deletes
by label stayed in the bench. Three traces (`operator-image-change`,
`operator-image-change-minio-unhealthy`, `operator-pool-added-with-a-new-image`)
ended with four pre-pull pods a cluster would have deleted. The bench now carries
out the `DeleteCollection` with the reactor the pre-pull tests already used
(`deleteCollectionOfPods`, note 42). The traces lose those four state lines each and
nothing else: the calls to the API are the same. This had to come before the
pre-pull fix of review 08, whose trace has to show the pods going.

## Mutation check

`mutate-l6b.sh` (KB `tools/mutation-checks/`) breaks the split in 19 ways, one at a
time: the modes swapped; each mode method made a no-op or its condition made
false; each call of a mode method or step from the shared code removed; a step
that drops the tenant it wrote. 17 are caught by `TestSyncModes`. The two that
survive are one branch, below.

## Found on the way: a branch that cannot run

The StatefulSet mode deletes a pool's pods when the system configuration (the
`MINIO_*` environment of the MinIO container) of the expected StatefulSet differs
from the live one. It was added upstream in
[minio/operator#2253](https://github.com/minio/operator/pull/2253) (August 2024,
"Avoid system cfg changed can't restart"). The comparison runs after the template
write a few lines above, and that write assigns its result to the live StatefulSet;
when no write was needed, `poolSSMatchesSpec` found the environment equal. Either
way the two sides are the same, and the pods are never deleted here. That was so in
upstream too, from the commit that added it.

The split keeps it as it was (a move changes no behavior). Whether the StatefulSet
mode needs it, and where, is a question of its own.

## Why not the obvious alternatives

- **Leave the branches where they were.** This was the first proposal, on the
  grounds that moving upstream code makes later upstream merges harder. There is no
  upstream to merge from: minio/operator is archived (note 47).
- **A flag in a struct instead of an interface.** It keeps six `if` statements, only
  shorter. With an interface the mode is chosen once, and a reader sees each mode
  whole.
- **Split all of `syncHandler`, the certificates and services too.** Those steps do
  not depend on the restart mode; moving them is a refactor with another purpose,
  and the agreed scope was the split by mode.
- **Unit tests per step instead of golden traces.** They would test the new methods
  against what their author believes they do. A trace taken before the move records
  what the code did, including what nobody noticed it did; a move that changes any
  call, any event or any result shows up as a diff.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok, after each commit.
- `TestSyncModes`: the golden files taken on master; identical after the move
  commit and after the mode commit.
- Mutation check: 17 of 19 caught; the 2 survivors are the dead branch above.

When a later change alters behavior, regenerate with
`go test ./pkg/controller/ -run TestSyncModes -update-sync-golden` and read the
diff: every line of it is a change of what the Operator does.
