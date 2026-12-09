# 39 - the gates of a restart: no template write past a blocker, no stale revision, drives after a fallback

Date: 2026-12-09. The second fix pull request (R2) after the external review of
#41-#48 (review 03, findings 1.3, 1.4, 2.3). An independent agent verified each
finding with a reproduction test. Agreed by Alexander before `.9`. 1.4 and 2.3
are in the released `.8`; 1.3 is new with note 32.

## What

### No template write while a blocker other than health holds (1.4)

Before a restart writes the new templates, the preconditions are checked
(`TenantNotHealthy`, `KESNotReady`, `OrderedReadyWithProbe`). A pod that cannot
start on its revision was an exception: with one, every blocker was passed over
and the template written.

For the classes Template and Sidecar that is the intent: the broken pod is
replaced whatever holds. For ServersImage and Servers it was not. The next sync
dropped only `TenantNotHealthy` and stayed `Blocked` on `KESNotReady` or
`OrderedReadyWithProbe`. So the new template sat on an OnDelete StatefulSet while
the restart was held, possibly for hours. Any pod re-created meanwhile (a drain,
an eviction) started on the new binary or configuration and could not join the
others: a second server out on a tenant that already missed one.

Now `holdingWrite` decides what keeps the templates from being written:

- no broken pod: every blocker;
- a broken pod with the class Template or Sidecar: none (unchanged);
- a broken pod with ServersImage or Servers: every blocker except
  `TenantNotHealthy`.

Only those are recorded in `blockedBy`, so `TenantNotHealthy` no longer shows
where it does not hold. The broken-pods branch also sets the tenant state
`Restarting MinIO Pods`, as the main path does.

### No stale update revision on pods (2.3)

`relabelPods` moves an up-to-date pod to the pool's update revision when the
revisions differ only in serialisation. It ran before the wait for the StatefulSet
controller and did not check that the update revision records the desired
template. The failing sequence is a change taken back:

1. A -> B written and not applied;
2. back to A, and A written again;
3. on the next sync the controller had not caught up (`updateRevision` still B),
   and `relabelPods` stamped B on pods that run A;
4. the sync after that took them for outdated and restarted every server at once,
   for nothing.

Now `relabelPods` skips a pool whose update revision does not record the target
(`view.updateMatches`). The Metadata branch also waits for it
(`updateRevisionsReady`) before `patchPodMetadata`. That is a guard: the
`observedGeneration` wait already covers it, and the review's case of an empty
update revision is not one the StatefulSet controller produces.

### Drives checked after a fallback in the Sidecar class (1.3)

An Operator upgrade patches the sidecar pod by pod. Note 32 gated the next pod only
on the previous patch and every pod Ready, since "MinIO did not restart". That
holds for a patched pod. It does not hold for a pod deleted instead
(`RestartPatchFallback`: images rewritten by a webhook, or a refused update). That
pod's server restarted, and the next pod went as soon as the new pod was Ready,
before the peers had reconnected its drives. `.8`, which rolled that class like
Template, had the check.

Now, when a pod on the target carries no record of a patch for it
(`restarts.PatchedFor`), the next pod goes only once every server sees every drive
(`serversSeeAllDrives`, as for the class Template). The record survives an
Operator restart, so the check needs no memory of the fallback. A pod that was on
the target before the roll triggers the check too, which is harmless.

## Why not the obvious alternatives

- **Move the `observedGeneration` wait above `relabelPods`.** It fixes 2.3 as well.
  But it would also hold the "nothing to restart" path, and with it `Done`, on every
  StatefulSet status update. Checking the revision is narrower.
- **Always check the drives in the Sidecar class.** A patched pod's server did not
  restart; asking every server for its drives before each of N pods adds N rounds
  of admin calls to an upgrade that measured 0 failed requests (KB report 16).

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok.
- `restarts_gates_test.go`, built on the verifying agent's reproduction tests. Each
  test fails on `261673a4` (`restarts.go` and `inplace.go` of master):
  - `TestSidecarAfterFallbackWaitsForDrives`;
  - `TestBrokenPodNoWriteWhileOrderedReadyHolds`, `TestBrokenPodNoWriteWhileKESHolds`;
  - `TestBrokenPodRestartSetsState`;
  - `TestRelabelWaitsForUpdateRevision`;
  - `TestMetadataWaitsForUpdateRevision`.
- The agent's own tests for 1.3, 1.4 and 2.3 pass on this change.
