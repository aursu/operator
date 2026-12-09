# 42 - pre-pull pods go when the pre-pull ends; each node's pool; the opt-out clears the restart

Date: 2026-12-09. Leftovers of the external reviews, in `.9` (Alexander,
2026-12-09; L2):

- review 02 1.9: pre-pull pods left after PrePulling, and in statefulset mode;
  `status.restart` never cleared there;
- review 02 2.3: the pre-pull pod takes the first pool's security context, and no
  runtime or priority class;
- review 03 2.4 (1)-(3): what the pod asks for against `install.md`; the first
  pool's template on every node; pods left after PrePulling -> Blocked -> another
  target.

## What

- **The pre-pull pods go when the pre-pull ends.** Until now they were deleted
  when the templates were written, or when a pre-pull was replaced while still in
  `PrePulling`. A pre-pull that ended otherwise left its pods: held (`Blocked`),
  refused (`Failed`), then replaced by another change or the Tenant taken back. A pod
  stuck in `ImagePullBackOff` on a wrong tag, the likely reason for the change,
  kept its share of the quota. Now `setRestartStatus` deletes the tenant's pre-pull
  pods once the phase leaves `PrePulling`, or the target changes, after its write
  succeeded. That one place covers all those paths.
- **Each node gets its pool's template.** The pre-pull pod on a node takes the
  security context, the runtime class and the priority class of the pool whose
  outdated pod runs on that node (`nodeTemplate`). The pull runs under the node's
  runtime (gVisor, Kata) and in the quota scope of the tenant's pods.
- **The opt-out clears the restart.** A tenant moved to `v1.min.io/restarts:
  statefulset` keeps no `status.restart` and no pre-pull pods
  (`clearRestartStatus`). Left there, they showed a phase and a target that nothing
  works on any more.
- **`install.md` states the requests per image.** A pre-pull pod asks for 100m CPU
  and 128Mi per image it pulls: 200m and 256Mi when an Operator upgrade and a new
  MinIO image come together. The code is unchanged here: halving each container
  would starve `minio --version` for no gain.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok.
- `restarts_prepull_test.go`:
  - `TestPrePullPodsGoWhenThePrePullEnds`. The case "blocked, then another target"
    fails on master; "back to what the pods run" is a regression guard (master
    already handled it);
  - `TestPrePullPodTemplateOfTheNodesPool`;
  - `TestClearRestartStatus`.
- The fake clientset does not carry out a DeleteCollection, so the bench gets a
  reactor that does (`deleteCollectionOfPods`). On a cluster the deletion of
  pre-pull pods is seen in the Kind job `test-operator-restarts`.
