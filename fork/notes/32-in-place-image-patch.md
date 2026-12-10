# 32 - the Operator patches images in place: a new MinIO image, an Operator upgrade

Date: 2026-12-09. Part 4 of the delivery of [note 22](22-operator-driven-restarts.md)
(issue #31), second half. It uses the building blocks of
[note 31](31-in-place-patch-building-blocks.md). `updateServer` is removed in a
pull request of its own (note 33).

## What

`syncRestarts` (`pkg/controller/restarts.go`), once the templates are written:

- **ServersImage** (the MinIO image, alone or with the sidecar image and pod
  metadata) is applied by `restartAllServers`:
  - every outdated pod is patched in place at once, with one Update per pod
    (`patchInPlace`, `restarts.InPlacePod`);
  - only the containers whose image changed restart: `minio`, and `sidecar`
    when its image changed too;
  - event `RestartImagesPatched`.

  The broken-pods branch goes the same way. A new image also repairs a pod
  that crashes on the old one or cannot pull it.
- **Sidecar** (an Operator upgrade):
  - one pod at a time is patched in place (event `RestartSidecarPatched`);
  - `nextSidecarPod` picks the next pod only when the previous patch has taken
    effect and every pod is Ready;
  - MinIO does not restart.
- **Fallback to deletion**, per pod (`patchOrDelete`, event
  `RestartPatchFallback`), when a pod cannot be patched:
  - its images differ from its revision's: a webhook rewrote them on create;
  - its revision is unknown;
  - the API server refuses the Update (Forbidden or Invalid: a webhook or a
    policy).
- **The update revision must record the target** (`updateRevisionsReady`,
  `view.updateMatches` from `restarts.RevisionMatches`). Until it does,
  nothing is patched and nothing is deleted. The status message says what the
  restart waits for.
- **Done and `podsUpdated`:**
  - a pod patched for the target counts as updated only once each patched
    container runs under a new container ID (`restarts.PatchVerified`);
  - `Done` waits for that too (`patchesVerified`).
- **Tenant state:** `Restarting MinIO Pods` while servers restart (ServersImage,
  Servers, Template); `Updating MinIO Pods` for Sidecar and Metadata, which
  restart no server.
- **Pre-pull** (`prePullNeeded`) also pulls the new sidecar image, on the
  nodes of outdated pods whose revision runs another one. The pull container
  runs the image's entrypoint with `--version`.
- **Tests:**
  - unit (`restarts_inplace_test.go`, on the fake-client bench of
    `restarts_servers_test.go`):
    - ServersImage patched, not deleted; `Done` only after the containers
      restarted;
    - the fallback, for rewritten images and for a refused update;
    - the wait for the update revision;
    - Sidecar one pod at a time;
    - a broken pod repaired by the patch;
    - pre-pull of the sidecar image;
  - Kind (`testing/operator-restarts.sh`):
    - ServersImage: pod UIDs unchanged, `minio` restarted on every pod, init
      containers not run again, `RestartImagesPatched`;
    - Sidecar: the same sidecar image under a second tag set on the Operator.
      UIDs unchanged, `minio` not restarted, `sidecar` restarted on every pod,
      8 `RestartSidecarPatched`, at most one pod not Ready at a time;
  - `tenant-hotfix-update.sh` waits for `RestartImagesPatched` instead of
    `RestartServers`.

## Why

- **The window of an image change.** Deleting every pod costs graceful stop,
  scheduling, volumes and the init container: 4.9 s on kind, 17-25 s on the
  office cluster. Patching the image costs the container restart: at most
  1.0 s on kind with aursu/minio #160 (note 22, E5).
- **The cost of an Operator upgrade.** Until now it rolled every tenant one
  pod at a time, like any template change: 7-10 failed requests per pod on
  the bench (note 25). Now no server restarts.
- **Why the sidecar goes pod by pod.** A pod's readiness is the sidecar's
  probe (`/ready` on 4444). A pod whose sidecar restarts is not Ready and
  leaves the Service. Patched on all pods at once, the Service would have no
  endpoint for a moment, with every server running. Internals article:
  `operator/pool-pod-readiness-and-in-place-patch.md`.
- **Why the sidecar image is pre-pulled.** The kubelet stops a container
  before it pulls its new image. In a combined change (Operator upgrade and
  a new MinIO image) every pod's sidecar would wait for the pull at once.

## Why not the obvious alternatives

- **Delete the pod when its update revision does not record the target
  yet.** The StatefulSet would re-create it from that revision: the old
  template, outdated again, deleted again. Waiting is safe. After
  `observedGeneration` the revision catches up within a sync.
- **Fall back for the whole tenant when one pod cannot be patched.** The
  pods that can be patched lose nothing by it. All go at the same moment
  either way.
- **Gate the next sidecar on the server's drives (`StorageInfo`), as for
  Template.** MinIO did not restart, so its peers lost nothing. The new
  sidecar running and the pod Ready again is the criterion.
  **Corrected 2026-12-09 (note 39):** that holds for a patched pod. A pod
  deleted instead (`RestartPatchFallback`) did restart its server; after such
  a pod the next one now waits until every server sees every drive.
- **Patch the sidecar on all pods at once.** See above: the Service would
  empty.

## Changed against the plan

- **`OrderedReadyWithProbe` still holds a ServersImage change.** The plan
  said the blocker applies only to the deletion paths, since an in-place
  restart creates no pod. But a pod that cannot be patched is deleted
  (fallback). With every pod refused, that is the deletion of every pod, and
  `OrderedReady` waits for pod 0 for ever. Checking the blocker per path
  would also need a check in the middle of a patch round. Kept as it is: such
  a pool needs `Parallel` (note 20), as for a configuration change.
- **A stale update revision waits** instead of falling back to deletion
  (above). Found while writing the switch-over.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2: clean. golangci-lint v2.15.0: 0 issues.
- `go test -race ./pkg/...`: ok.
- shellcheck with the CI's options on the changed scripts: clean.
- Mutation check: 12 mutations of the new code. Each one makes a test fail:
  - ServersImage deleted instead of patched;
  - `Done` without verification;
  - `podsUpdated` before verification;
  - the next sidecar before the previous one restarted;
  - rewritten images patched;
  - a refused update not deleted;
  - no wait for the update revision;
  - state `Restarting MinIO Pods` for a sidecar change;
  - Sidecar rolled like Template;
  - a broken pod deleted on an image change;
  - the sidecar image not pre-pulled, or pre-pulled only for unknown
    revisions.
- Kind: the CI jobs of this pull request.
- Bench numbers: below, "Measured on the bench".

## Measured on the bench

The `.9` candidate (master after #68) on kind, one node, a tenant of 2 pools × 4
servers × 2 drives, `Parallel`, under load: about 4 requests per second from each
of six watchers (four reading from the servers of one pool directly, one reading
through the Service, one writing), MinIO `RELEASE.2026-12-10T11-34-10Z.aursu.13`.

| Change | What happened | Failed requests |
|---|---|---|
| Operator upgrade, only the sidecar image changes | the sidecar patched in place on the 8 pods, 2 s apart; MinIO not restarted (`restarts=0`); `Done` 19 s after the upgrade | 0 of about 3,100 |
| a new MinIO image (three runs) | pre-pull and the configuration check (note 54) 8 s, then every `minio` container patched at once; `Done` 15-16 s after the change | in a window of 1.4-2.7 s: 7-12 of about 385 reads per watcher, 0-8 of about 320 writes |

The image change of the Operator before part 4 deleted every pod: 4.9 s of
deletion and start on kind alone (above), and an Operator upgrade rolled every pod
one at a time at 7-10 failed requests per pod (note 25).

## Limits

- A ServersImage change of a pool that is `OrderedReady` with a probe on the
  MinIO container stays blocked (above).
- A pod that cannot be patched restarts like a deleted pod: the window of the
  deletion path for that pod.
- **Rule for later releases** (note 31): a release that changes what the init
  container produces must change its spec beyond the image. Otherwise its
  pods keep the output of the old init container.
- The opt-out (`v1.min.io/restarts: statefulset`) is unchanged here. Its
  image change still tries MinIO's in-place update; note 33 removes that.
