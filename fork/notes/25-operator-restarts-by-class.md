# 25 - the Operator restarts the pool pods, by class

Date: 2026-12-08. Part 2 of the delivery of [note 22](22-operator-driven-restarts.md)
(issue #31), second half. It uses the building blocks of
[note 24](24-restart-building-blocks.md). Part 3 (the rendered configuration
Secret) goes into the same release. Until then the configuration still
reaches the servers as before: the init container and the sidecar write
`config.env` from the live sources.

## What

- **Pool StatefulSets on `OnDelete`** (`statefulsets.NewPool`), unless the
  Tenant carries `v1.min.io/restarts: statefulset`
  (`Tenant.RestartsByOperator`). The StatefulSet still creates missing pods
  from its update revision. It never replaces a pod.
- **`syncHandler`** in the default mode skips four steps of the
  `RollingUpdate` path: the image guard, MinIO's in-place update, the
  template write and the system-configuration pod deletion. After the pool
  loop it calls `syncRestarts` (`pkg/controller/restarts.go`). With the
  annotation, the `RollingUpdate` path runs unchanged.
- **`syncRestarts`**, each sync, from what it finds:
  1. Desired templates by a server-side dry-run of every pool, the target
     hash, and every pod classified by its own ControllerRevision.
  2. Nothing to do: the target is recorded (event
     `RestartTargetRecorded`), and pods whose revision differs only in its
     serialisation are relabelled. Once every pod is Ready, the phase is
     `Done`.
  3. Preconditions (note 24): `TenantNotHealthy`, `KESNotReady`,
     `OrderedReadyWithProbe` hold a restart back (phase `Blocked`, event
     `RestartBlocked`). Pods that cannot start on their revision are
     replaced regardless.
  4. Validation: a dry-run create of replica 0's pod from each new template
     (Pod Security, quotas, webhooks). A refusal writes nothing (phase
     `Failed`, event `RestartValidationFailed`) and is retried every minute.
  5. Pre-pull: when outdated pods run another MinIO image, one pod per node
     of those pods runs `minio --version` from the new image. It has no
     tenant label, so Services, the health check and the budgets do not see
     it, and it tolerates every taint. The phase is `PrePulling` until every
     pull has finished. A failing pull shows in the status message
     (`ErrImagePull`, ...) and holds the restart back. The pre-pull pods are
     deleted when the templates are written, or when the target changes
     before that.
  6. All pool templates are written with the target annotation (phase
     `Applying`, event `RestartStarted`).
  7. After `observedGeneration`, by class:
     - **Servers, ServersImage**: every outdated pod deleted at once, by UID
       (event `RestartServers`);
     - **Template, Sidecar**: one pod at a time, the first one of the first
       pool first (event `RestartPod`). The next pod goes only when every
       pod is Ready and the server of every pod sees every drive online;
     - **Metadata**: labels, annotations and the revision label patched on
       the live pods.
  8. Deletions are expected by UID (note 24). The pod informer's delete
     handler clears them. Until then the sync waits.
- **ClusterRole** (helm and kustomize): `get` and `list` on
  `controllerrevisions`.
- **Tests**:
  - unit tests for the pure helpers: candidate StatefulSet, check pod,
    pre-pull nodes and pod, metadata patch, readiness, blockers, and
    `NewPool`'s strategy;
  - Kind: `testing/operator-restarts.sh` (job `test-operator-restarts`) on
    two pools. It covers Metadata, Template with an Operator restart
    midway, an image that cannot be pulled, ServersImage, and the opt-out
    annotation with an image change on the `RollingUpdate` path;
  - `tenant-hotfix-update.sh` now waits for `RestartServers`.

## Why the gate before the next pod looks at every server's drives

The first bench run gated the next Template pod on the pods being Ready and
on `StorageInfo` through the tenant Service showing every drive online. The
pods went 4 s apart, and three servers were away at once. Three findings,
each measured on the kind bench (`m-t`, 4 x 2 drives, EC:2):

- A pod is Ready as soon as its server listens (the sidecar's `/ready`).
  Its own `/minio/health/cluster` then answers 503 for 1-30 s.
- A restarted server answers `/minio/health/cluster` with 200 as soon as it
  has write quorum: 6 of 8 drives, while a peer's drives are still missing
  from its view. A gate on each server's cluster health let pod 2 go 2 s
  after pod 1 came back. Then pods 1 and 3 dropped to 503.
- `StorageInfo` is answered from the drive slots of the server asked. Asked
  through the Service, a server that sees everything answers for all.

So the gate asks each pod's server by its own address. Only when no server
reports a drive that is not `ok` does the next pod go. With that, in four
runs including one with the Operator killed midway, at most one server
answered anything but 200 at any second.

## Measured (kind bench, 2026-12-08)

aursu/minio `fix-a`/`fix-b`: aursu.9 with the restart tail fix (aursu/minio
#160). Load: one write and one read per 200 ms through the Service, and one
read per pod directly. A request fails on an error or after 3 s.

| Change | What the Operator did | Duration | Failed requests (Service w / r) |
|---|---|---|---|
| image (ServersImage) | pre-pull 2 s, write, 4 pods deleted at once | 10 s to Done | 1 / 1, all within 3 s |
| liveness probe (Template) | 4 pods one at a time, 28-36 s apart | ~100 s | 18-27 / 18-28, spread over the roll |
| pod label (Metadata) | 4 pods patched, no restart | 3 s | 0 / 0 |
| image that cannot be pulled | pre-pull pod `ErrImagePull`, nothing written | held | 0 / 0 |
| back to the running image | pre-pull pod deleted, `Done` | 4 s | 0 / 0 |
| Template, Operator killed after pod 1 | the new Operator went on from pod 2, 29 s later | ~95 s | 19 / 18 |
| `v1.min.io/restarts: statefulset` and back | strategy `RollingUpdate`, then `OnDelete` | 8 s each | pods unchanged |

## What this changes in note 22

- **The Template class is not free for clients.** One server away at a time
  keeps quorum, but requests that land on the restarting server fail. A
  pod is Ready and in the Service 1-30 s before its server serves (see the
  MinIO side below), and requests in flight to a server that goes away
  hang. Over a roll of four pods, 3 % of the requests failed, against 1-8
  failed requests within 3 s for all servers at once. Note 22's "no
  window" for this class does not hold on this bench.
- **One pod at a time stays for this release** (Alexander, 2026-12-08),
  with its cost stated here. A prototype that restarts a canary and then
  the rest at once was measured against it on the same bench (window
  300 s, failed writes + reads through the Service):

  | Servers | One pod at a time | Canary, then the rest at once |
  |---|---|---|
  | 4 | 87 s, 29 failed, quorum kept | 18-36 s, 32-42 failed, 1-2 s with no server at write quorum |
  | 8 | 175-200 s, 74-79 failed, quorum kept | 26-42 s, 15-32 failed, 2-4 s with no server at write quorum |

  One pod at a time costs about 7-10 failed requests per pod; the canary
  variant stays at 15-42 on both sizes. On 4 servers one at a time is no
  worse and keeps quorum; from about 6 servers up the canary variant is
  cheaper and much faster. A later release may switch by pool size, and
  keep one at a time for changes that affect scheduling (requests, node
  selector, affinity, tolerations, topology spread, priority), where a
  canary on one node proves nothing for the others.
- **The MinIO side** (both to be looked at in aursu/minio):
  - The restart tail fix (#160) reacts only to the first connection of each
    peer at start-up. When a peer restarts later, the other servers refill
    its drive slots only on the 15 s monitor tick.
  - The first server of the pool (`pod 0`) waited 20 s after every restart
    for its peers to accept its grid connections ("remote disconnected").
    Pods 1-3 waited 0-4 s.

## Why not the obvious alternatives

- **Gate on Ready, or on each server's `/minio/health/cluster`.** Measured
  above: neither says that the servers see each other again.
- **Gate on one `StorageInfo` through the Service.** It answers from one
  server's view (above).
- **A fixed wait after each pod.** The time a server needs varied from 1 to
  30 s between pods of the same pool, so any fixed wait is either too long
  or too short.
- **Delete the pod and let the StatefulSet's `RollingUpdate` go on.** That
  is the path the opt-out keeps. It waits only for Ready.
- **Pre-pull with a DaemonSet.** It would run on every node, not only on
  the nodes of the tenant's outdated pods. It needs a selector and a
  rollout to wait on, and it leaves no per-node pull state as plain as a
  pod's container status.
- **Validate with the check pod of note 22 now.** That needs aursu/minio
  `--check-config` (Delivery 5). Until then the dry-run create catches what
  the API server refuses, and the pre-pull catches an image that cannot be
  pulled. A binary that starts and then fails is not caught.

## Fixed after a review of the building blocks

A review of PR A (note 24) found five faults. Four of them are reached only
now, through this sync, so they are fixed here:

- **A probe the change adds was not seen.** The preconditions are checked
  before the templates are written, and not again while the restart is
  `Applying` for the same target. An `OrderedReady` pool without a probe,
  changed in one step to a new image and a readiness probe, passed the
  check on its live template. Every pod was then deleted, and pod 0 waited
  for ever. `Preconditions.Desired` now carries the desired template of
  each pool, and a probe in either template blocks.
- **A pod deletion was expected after the request.** An unscheduled pod is
  removed at once, and the informer could report it gone before `Delete`
  returned. The deletion recorded afterwards was never observed, and the
  tenant waited out the 5-minute expectations ttl. The deletion is now
  expected before the request and forgotten (`ForgetDeletion`) when the
  request fails. The test delivers the observation inside `Delete`; with
  the old order it fails.
- **The configuration volume on one side only was `Template`.**
  `statefulsets.NewPool` mounts it only when the tenant has a configuration
  Secret, so adding or removing `spec.configuration` rolled one pod at a
  time. It is now `Servers`, and so is a template without the MinIO
  container.
- **A pod whose MinIO container never started was not unstartable.** The
  pod is `Running` as soon as the sidecar runs. A MinIO container waiting
  for a reason outside the list was never caught. Now a MinIO container
  that has not run once (no run, none ended, no restart) for longer than
  the `NotReady` limit since the pod was created makes the pod unstartable.
  `ErrImageNeverPull` and `RunContainerError` join the waiting reasons.
- **A KES StatefulSet at zero replicas counted as settled** (0 of 0
  ready). It now blocks.

`status.restart.podsUpdated` lost `omitempty`, so a restart that has not
replaced a pod yet shows 0 of `podsTotal`. It keeps `+optional`, and the
regenerated `restart` block of the CRD is byte-identical.

Not changed:

- **Pod order by name** (`pool-0-10` before `pool-0-2`). No decision
  depends on it.
- **nil checks in `TemplateFromRevision` and `TargetHash`.** No caller
  passes nil.
- **Immutable StatefulSet fields in the dry run.** The candidate is the live
  StatefulSet with only the template and the strategy replaced.
- **`KES == nil` when KES is enabled.** The sync already puts in a
  placeholder that is not settled when the StatefulSet is missing.

## Limits

- What the sync writes before the pools is not validated. That covers a
  new pool's StatefulSet and one re-created for `podManagementPolicy`
  (note 20), which comes back with the Tenant's template at once.
- A sidecar-only change (an Operator upgrade) rolls like Template until
  Delivery 4. `updateServer` is not called in the default mode.
- For Delivery 4: `ServersImage` absorbs `Sidecar` and `Metadata`. An
  in-place image patch for `ServersImage` must patch the sidecar and init
  images and the pod metadata too, or the pod gets the new
  `controller-revision-hash` with the old sidecar.
- The configuration (`config.env`) is not part of the template until
  Delivery 3. A change of `spec.env` or of the configuration Secret reaches
  the servers as before.
