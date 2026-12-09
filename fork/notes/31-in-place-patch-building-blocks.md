# 31 - in-place image patch building blocks

Date: 2026-12-09. Part 4 of the delivery of [note 22](22-operator-driven-restarts.md)
(issue #31), first half (PR A). Nothing calls the new functions yet, and the
Operator behaves as before. The second half (PR B) patches the pods of a
change of the class `ServersImage` or `Sidecar` in place, instead of
deleting them.

## What

- `pkg/restarts/inplace.go`, pure functions:
  - `InPlacePod(pod, from, to, revision, target)` returns the pod brought
    from the template of its own revision (`from`) to the target template
    (`to`) without a new pod:
    - the images of `minio`, `sidecar` and the init container
      `validate-arguments` taken from `to`;
    - the labels and annotations of `from` replaced by those of `to`
      (`TargetMetadata`). Keys the pod got from elsewhere (the StatefulSet
      controller, admission) stay;
    - `controller-revision-hash` set to the pool's update revision;
    - the annotation `v1.min.io/restart-patched`, with the target and the
      current container ID of every container whose image changes.

    It refuses the classes `Template` and `Servers`: they need a new pod.
  - `PatchVerified(pod, target)`: every container the patch changed runs
    under another container ID than before the patch. A pod without a
    record for `target` has nothing to verify.
  - `ImagesRewritten(pod, from)`: a live image of one of the three
    containers differs from the image of the pod's revision. Something
    rewrites images when pods are created (a mutating webhook). Such a pod
    is deleted instead of patched (note 22).
- `pkg/restarts/revision.go`: `RevisionMatches(revision, desired)`. A pod
  gets a pool's update revision without being re-created only when that
  revision records the desired template, so a StatefulSet whose controller
  has not caught up never has its older revision stamped on a pod.
- `pkg/apis/minio.min.io/v2`: the constant `RestartPatchedAnnotation`.
- Pre-pull (`pkg/controller/restarts.go`): a pre-pull pod now pulls a list
  of images, one container per image, each container with the security
  context of the template container whose new image it pulls. A pod has
  pulled only when every container ran. `prePullNeeded` still returns only
  the MinIO image. PR B adds the sidecar image when it changes.

## Why

Measured on kind (note 22, E1-E4):

- Patching the image of a live container restarts that container only. The
  pod keeps its UID, the other containers keep running, and the init
  container does not run again.
- Under `OnDelete` a pod relabelled to the update revision counts as
  updated for the StatefulSet.

An image change of MinIO then costs a restart of the `minio` container on
every pod (at most 1.0 s on kind), instead of every pod deleted and
re-created (4.9 s on kind, 17-25 s on the office cluster). An Operator
upgrade changes only the images of the sidecar and the init container. It
then restarts the sidecars and no MinIO server. Today it re-creates every pod
one at a time, like any template change.

`ServersImage` absorbs `Sidecar` and `Metadata` (note 25, Limits). So
`InPlacePod` writes all three images and the metadata in one Update.
Otherwise the pod would carry the new `controller-revision-hash` with the
old sidecar.

### The init container

Its image is patched too, although that restarts nothing (E2). Otherwise the
live pod would differ from the revision named by its label. The init
container's work is to copy the rendered configuration of the pod's revision
into the pod. That work is the same before and after an Operator upgrade
that changes only its image. **Rule for later releases:** a release that
changes what the init container produces must change its spec beyond the
image (an argument, a mount). That is the class `Template`, and the pods are
re-created. A marker field for this is not added now. Adding one would itself
change the template at the next upgrade.

### Why the patch record holds container IDs

A pod relabelled in place counts as updated at once, before the kubelet has
restarted anything. The Operator must not report the restart done, or patch
the next pod of a sidecar change, before the new container runs. The
container ID is what changes when the kubelet starts a new container:

- The ID before the patch goes into the same write as the new image, so the
  record survives an Operator restart.
- The ID is taken whatever the container's state. For a container in
  `CrashLoopBackOff` it is the last one that ran. Only a container started
  after the patch has another ID.

## Why not the obvious alternatives

- **Compare `containerStatuses[].image` with the new image.** The runtime
  reports the reference in its own form: containerd writes
  `docker.io/library/x:tag` for `x:tag`. And two tags of one image may be
  reported under the first one pulled. The container ID has neither
  problem.
- **Compare `restartCount`.** It also rises when the old container crashes
  and restarts on the old image. A new container ID together with the
  `Running` state is the same signal without that ambiguity, as long as the
  ID was recorded before the patch.
- **A strategic merge patch instead of an Update.** An Update with the pod
  as read carries its `resourceVersion`. A pod that changed since the
  informer saw it is refused with a conflict and patched in the next sync,
  never twice for one target.
- **Verify the server's version after the patch** (note 22, step 8). There
  is no reliable mapping from an image reference to the version a server
  reports. A new container plus a Ready pod is the criterion. The tenant's
  health check does the rest.
- **A second pre-pull pod per node for the sidecar image.** One pod with a
  container per image keeps one pod per node and target, under the existing
  name. Its state is still one pod's status.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2: clean. golangci-lint v2.15.0: 0 issues.
- `go test -race ./pkg/...`: ok.
- Mutation check: 14 mutations of the new code. Each one makes a test fail:
  - from-only keys kept;
  - init image not patched;
  - the class guard removed;
  - every container recorded;
  - container ID or `Running` not checked;
  - only the first container verified;
  - target ignored;
  - a rewritten init image not seen, or a container the Operator does not
    own counted;
  - `RevisionMatches` always true;
  - `prePullPulled` satisfied by one container or by an unreported one;
  - one security context for every pull container.
