# 22 - the Operator restarts the servers, not the StatefulSet

Date: 2026-12-07. Revised the same day after an independent review (16
findings taken over, below) and Alexander's three decisions. This is a design
note; the parts land in separate pull requests (Delivery). Issue #31.

## What

A tenant's pool StatefulSets get `updateStrategy: OnDelete`. The StatefulSet
still creates every missing pod from its update revision, so a pod lost to a
node failure comes back without the Operator. But it no longer replaces pods
when the template changes. The Operator does, in the way that the change
needs:

| Class | What changed | How the pods get it | Window |
|---|---|---|---|
| **Servers** | something MinIO compares between servers at start-up: the binary (`spec.image`), the rendered configuration (any `MINIO_*`, the arguments) | all servers of the tenant at once | image only: the `minio` container patched in place on every pod, at most 1.0 s on kind; configuration: every pod deleted at once, at most 4.9 s on kind, 17-25 s on the office cluster |
| **Template** | anything else in the pod template (resources, probes, scheduling, volumes, security context, ...) | one pod first, as a canary; then the others one at a time, each after its server is back with all its drives | none for clients (one server away at a time) |
| **Sidecar** | only the sidecar and init container images (an Operator upgrade) | patched in place pod by pod; MinIO keeps running | none |
| **Metadata** | only pod labels and annotations (`spec.poolsMetadata`) | patched on the live pods | no restart |

If one sync carries changes of several classes, they go together in the
strongest class. For example, a new image together with a new configuration
means one deletion of every pod, with both already in the template.

Why the classes are drawn there: at start-up a MinIO server compares its
binary checksum, endpoints, command line and `MINIO_*` hashes with its peers.
It goes on only when half of them match (`cmd/bootstrap-peer-server.go`). A
change of any of these, rolled one pod at a time, refuses writes for the
whole roll: ~2 min 12 s for 7 x 2 servers on the office cluster (#31).
MinIO's own guidance is the same: upgrade and restart all servers at once.
A change that MinIO does not compare restarts fine one server at a time. A
one-pod canary then catches a pod that cannot be created, scheduled or
started (quota, Pod Security, a webhook, a missing volume, requests that do
not fit on the node of a local volume) while the other servers keep serving.
(Alexander, 2026-12-07: classes as above.)

## The rendered configuration

The Operator renders a server's whole `config.env` itself, from the same
sources the init container and the sidecar use today
(`pkg/configuration/tenant_configuration.go`):

- the configuration Secret;
- the resolved `spec.env[].valueFrom` values;
- the live Tenant: `MINIO_ARGS` from the pools, literal `spec.env`, the KES
  variables, domains, `MINIO_SERVER_URL`.

It writes the result into an immutable Secret named after its content hash,
`<tenant>-config-<hash>`, owned by the Tenant. The pod template refers to
that Secret. The init container copies the file from it and reads neither
the Tenant nor any other Secret. The sidecar no longer rewrites `config.env`.

So configuration becomes part of the StatefulSet revision:

- A configuration change is a template change of the class **Servers** and
  goes the same way as an image.
- A pod that starts for any reason (re-created, rescheduled, its container
  restarted) gets exactly the configuration of its revision. Before, it got
  whatever the sources held at that moment.
- The Operator's admin calls use the root credentials of the configuration
  the running servers have: the Secret of the pods' revision. Before, it
  used the user's Secret (`getTenantCredentials`), and a rotation that the
  servers had not loaded yet locked the Operator out.
- The Operator keeps the Secrets of the update revision and of every
  revision a pod still runs. It deletes older ones.

(Alexander, 2026-12-07: option (b). Option (a), an in-process
`ServiceRestart` for configuration changes, is a later optimisation; see
Alternatives.)

## When a change is applied

- **A change of the Tenant** (image, pools, `spec.env` literals, resources,
  ...) is the user's intent. The Operator applies it in the next sync.
- **A change in a referenced Secret** (the configuration Secret, a Secret
  behind `valueFrom`: typically a rotation by External Secrets) is not
  applied by itself. The Operator renders the candidate, validates it and
  reports it as pending, in the tenant status and an event, with its hash.
  It applies it only when the Tenant carries the annotation
  `v1.min.io/apply-configuration: <that hash>`. A hash that is not the
  pending one is ignored, so a confirmation never applies a newer candidate
  that nobody has seen. (Alexander, 2026-12-07: by confirmation.) Without the
  confirmation nothing restarts, as today.
- The Operator watches the tenants' Secrets with a metadata-only informer,
  mapped to tenants through `spec.configuration` and the `valueFrom`
  references. A short settle time joins a rotation of several Secrets into
  one candidate. Today the Operator watches Secrets only in its own
  namespace and never sees these changes.

## Why validation comes first

The one-at-a-time roll was a natural canary: the first pod with a bad
configuration never became Ready, the roll stopped, and the other servers
kept running. A restart of all servers at once removes that brake.

Under `OnDelete` any pod that starts takes the update revision. So for the
class **Servers**, a template must not be written before it has passed
validation:

1. **Static checks in the Operator**, only what it knows for sure:
   - every referenced Secret and key exists;
   - the configuration Secret parses;
   - root credentials are present;
   - a server-side dry-run create of one pod from the new template is
     accepted (quota, Pod Security, webhooks).
2. **Pre-pull**: the new image is pulled on every node that holds a pod of
   the tenant, by one short-lived pod per node, and the change goes on only
   when every pull succeeded. The kubelet stops a container whose image
   changed before it pulls the new one (`kuberuntime_manager.go`), so a
   missing image on one node would otherwise keep that server down for the
   pull, or for good.
3. **A check pod** running `minio server --check-config` (a new aursu/minio
   mode, Delivery 5). Only for a new binary or a new configuration. Its
   specification comes with that part; the review's points are open there:
   - endpoint resolution outside the StatefulSet;
   - its own labels, so the Services, the health check and the budgets do
     not count it;
   - only the candidate file mounted;
   - structured output with its own exit code;
   - subsystems that connect out (LDAP, OpenID, notification targets) are
     compared against a run on the current configuration, so only new
     failures block;
   - a per-tenant annotation to skip it.

A failed check writes no pool StatefulSet template, renders no configuration
Secret into a template and restarts nothing. The reason goes into the tenant
status (field names and check classes, never values or free text from the
server) and a Warning event.

Not covered by this claim: what the sync writes before the pools today
(certificates, Services, KES, the StatefulSets of new pools, decommission).
Moving those behind validation is not part of this change.

## How the Operator reaches the pods

Per tenant, all pools together (MinIO wants one binary and one configuration
across all of them), in one sync loop that is safe to resume at any step:

1. **Desired template.** A server-side dry-run update of each pool's
   StatefulSet gives the template as the API server would store it, with
   defaults. Nothing has changed if it equals the live one. Before, the
   Operator compared an un-defaulted template, so a change was almost always
   pending.
2. **Intent.** A change is recorded as a target: the hash of the desired
   templates, on the Tenant status and as an annotation on each StatefulSet.
   A restart is triggered only by a target the Operator recorded. A pod
   whose revision differs from `updateRevision` without such a target is
   only relabelled when the semantic diff after defaulting is empty. This
   covers a ControllerRevision that a Kubernetes upgrade re-serialises: the
   1.34 regression mitigated upstream by `StatefulSetSemanticRevisionComparison`.
3. **Classify per pod.** Each pod's own revision (its
   `controller-revision-hash`, looked up as a ControllerRevision) against
   the target. Never against `status.currentRevision`: before 1.37,
   `OnDelete` never advances it. Never against the live pod: admission adds
   to it. The tenant's class is the strongest among its pods.
4. **Preconditions.** No voluntary restart while:
   - the tenant is not healthy. Exception: pods that cannot start on their
     current revision (CrashLoopBackOff, ImagePullBackOff, Pending past a
     limit, Running and never Ready past a limit) are replaced at once, so
     that a fixed spec can repair a broken one;
   - for KES tenants, the KES StatefulSet is not updated and Ready:
     MinIO exits at start-up when the KMS does not answer;
   - for the class **Servers**, the StatefulSet is `OrderedReady` and the
     `minio` container has a readiness or startup probe. A pod that needs
     quorum to be Ready blocks the next pod for ever. The status asks for
     `Parallel` (note 20).
5. **Validate** (above), then write all pools' templates. A crash between
   two pools is a normal in-progress state, resumed from the target. This
   replaces today's image-consistency guard, which returns before the loop
   and turns such a crash into a dead end (`main-controller.go`).
6. **Wait for the StatefulSet controller**: `status.observedGeneration ==
   metadata.generation` before `status.updateRevision` is read.
7. **Apply**, by class:
   - Servers, image only: one Update per pod carrying the new image, the
     new `controller-revision-hash` and an annotation with the target, on
     all pods at once;
   - Servers, anything more: every outdated pod deleted at once, each with
     its UID as precondition, and the rest retried at once if one delete
     fails;
   - Template: one pod deleted, then wait until it is Running, its server
     answers and `StorageInfo` shows all its drives online, then the next;
   - Sidecar: per pod, the image fields and the label in one Update, the
     next pod once the sidecar is Ready;
   - Metadata: labels and annotations patched on the live pods.
8. **Verify** each pod: the container was restarted (new container ID or
   `restartCount`), it runs the target image (`containerStatuses[].image`,
   not `imageID`, which stays the same for one image under another
   reference), and the server is online on the target version.

If a live pod's `minio` image already differs from the image of its own
revision, something rewrites images (a mutating webhook registered for
CREATE). That tenant gets deletion instead of an in-place patch.

Progress is derived on every sync from the pods' revision labels and
annotations and the recorded target. An Operator restart resumes where it
stopped. Deletions are remembered by pod UID until the informer has seen
them (ECK expectations), so a pod just deleted is not counted as running.

This is the default for every tenant. The annotation
`v1.min.io/restarts: statefulset` keeps the StatefulSet's `RollingUpdate`
for that tenant. The rendered configuration Secret and the confirmation of
Secret changes still apply, but the StatefulSet then rolls every change one
pod at a time, as it does today. Switching the annotation while pods are
outdated starts that roll.

## Premises measured (kind 1.33.1, containerd 2.1.1; the #31 bench)

- E1: patching the `minio` image of a live pod restarts that container only;
  same pod UID, sidecar and init container untouched. The kubelet stops the
  container before it pulls the new image (read in the source; the bench
  images were local).
- E2: patching the init container image of a live pod restarts nothing, and
  the init container does not run again, not even after the `minio`
  container crashes. The Kubernetes documentation says the same from v1.20
  ("does not restart the Pod or trigger its recreation"). To be repeated on
  CRI-O (office test, phase H).
- E3: patching the sidecar image restarts the sidecar only; MinIO's uptime
  continues.
- E4: under `OnDelete` a template change touches no pod; a pod patched to the
  new image and relabelled is counted as updated by the StatefulSet. A
  change of `updateStrategy` alone creates no revision.
- E5: windows under load, one pool of 4 servers x 2 drives, images local.
  Load: a read and a write through the Service and a read on each server,
  ~5/s each; a request fails on an error or after 3 s.
  - With aursu.9, write quorum came back within 0-3 s, but some servers kept
    answering 503 until 13-19 s, whatever the method (patch all, delete all,
    in-process restart). The cause is in the server: it fills the drive
    slots of a peer whose link came up late only at a 15 s tick.
  - aursu/minio PR #160 (note 110) fills them when the link comes up. With
    it, the last failed request came at most 1.0 s after patching all
    containers (5 runs), 4.9 s after deleting all pods (4 runs), and 3.3 s
    after an in-process restart (12 runs). **The windows above assume a
    server release with that fix.**
  - Re-creating pods costs more on a real cluster: graceful stop,
    scheduling, volumes, init. On the office cluster `Parallel` measured
    22.6 s without the fix.
- The pod stays Ready while its server waits for its peers: the sidecar's
  `/ready` passes any HTTP answer (note 21). Ready is therefore not the
  criterion for the next step of the class **Template**; the server and its
  drives are.

## Alternatives

- **In-process restart for configuration** (option (a)): the Operator
  renders the file into an Operator-owned Secret, the pods keep their
  revision, and a `ServiceRestart` loads the new file (~2-3 s instead of a
  re-creation). It needs:
  - aursu/minio to report an id of the environment it loaded;
  - v2 `ServiceAction` with per-peer results, because the v1 handler answers
    200 when peers did not restart;
  - clearing removed variables on an in-process restart;
  - "loaded" bookkeeping that survives a lost status write.

  Deferred until the server side exists (Alexander, 2026-12-07).
- **Keep `RollingUpdate`, `partition` held at `replicas` for good**: there
  is no window, since template and partition go in one update, and a lost
  pod comes back from the old revision. That is the same guarantee as
  "validate before writing", given by Kubernetes. Not chosen: every
  all-at-once restart would have to lower the partition and raise it again,
  and a crash in between lets the StatefulSet roll on its own. `OnDelete`
  never moves a pod by itself.
- **The StatefulSet `Recreate` update strategy** (alpha in Kubernetes 1.37,
  beta and on by default in 1.38): it deletes all old-revision pods and
  re-creates them. It is per StatefulSet, not per tenant, too new for the
  supported range, and has no classes. To revisit when 1.38 is the floor.
- **Own pod controller instead of StatefulSets** (Strimzi's StrimziPodSet,
  CloudNativePG): pods would no longer start while the Operator is down.
  Strimzi names that as the price it accepted; we have no reason to pay it.
- **MinIO's in-place update** (`ServerUpdateV2`) for the image: needs the
  binary writable by the MinIO user and a signature in the image (finding 1).
  Patching the container image needs neither and keeps the image the pod
  runs equal to its spec. It is removed in Delivery 4, where it would
  otherwise restart the servers a second time.
- **One server first for a change of the class Servers**: with a new binary
  or new variables it waits for its peers at start-up and never reaches the
  configuration subsystems. It would check little and keep one server away.
  The check pod replaces it.

## Delivery

1. Skip MinIO's in-place update attempt for images without `minio.minisig`
   (10-40 s saved on every image change today).
2. `OnDelete`, target and intent, per-pod classification on the dry-run
   template, preconditions, the classes **Servers** (by deleting every pod),
   **Template** (canary) and **Metadata**, pre-pull, the guard replaced,
   expectations, the status, Kind tests on two pools.
3. The rendered configuration Secret in the template, init container
   copying it, sidecar rewrite removed, admin credentials from the running
   revision, the Secret watch, confirmation of Secret changes.
4. In-place image patch for **Servers** (image only) and **Sidecar**;
   `updateServer` removed. In-place patch done in notes
   [31](31-in-place-patch-building-blocks.md) and
   [32](32-in-place-image-patch.md).
5. aursu/minio `--check-config`, and the check pod.

2 and 3 go into one release. With 3 alone, a configuration change would
become a template change and roll one pod at a time: the worst case.

## Review taken over

Review 04, 2026-12-07, independent, read only. Taken into this revision:

- pre-pull (1);
- classes by what MinIO compares (2);
- restarts only by a recorded intent (3);
- `OrderedReady` with a quorum probe (4);
- KES first (5);
- the whole rendered file (6);
- credentials of the running revision (7);
- no `ServiceRestart` for configuration, so its splits are gone (8, 9);
- a Secret watch (10);
- one plan per sync (11);
- the guard (12);
- per-pod classification, and no write of `currentRevision` (13);
- the dry-run template (14);
- the check pod points (15, open);
- the narrowed claim (16);
- note 20's re-create only when the live template equals the target (17);
- verification (18);
- image rewriting (19);
- a health precondition, the honest `partition` row, `Recreate`, E2's
  documentation.

Not taken: the hash on port 4444, since there is no hash endpoint any more.
