# 40 - one round of in-place patches: a conflict does not end it; truthful events

Date: 2026-12-09. The third fix pull request (R3) after the external review of
#41-#48 (review 03, finding 2.1). An independent agent verified it with
reproduction tests. Agreed by Alexander before `.9`. All three are new with note 32.

## What

`restartAllServers` patches every outdated pod of a ServersImage change in one
round (note 32).

- **A conflict on one pod ended the round.** The Update of a pod carries the
  `resourceVersion` the informer saw. When the kubelet has just written that pod's
  status, the Update gets a conflict. The loop returned at the first conflict, so
  the pods after it waited for the next sync, at least a second, and a stale cache
  could repeat that. "All at once" became a stagger. Now a conflict is kept, the
  round goes on with the other pods, and the sync requeues afterwards. The pod with
  the conflict is patched in the next sync.
- **A pod that was gone counted as patched.** `patchInPlace` returned success for
  NotFound. So `patchOrDelete` reported the pod as patched, and the Sidecar class
  emitted `RestartSidecarPatched` for a pod that no longer existed. Now NotFound is
  `errPodGone`: not patched, not deleted. The StatefulSet creates the pod again from
  the update revision.
- **"0 of N outdated pods patched in place".** When every pod fell back to deletion
  (`RestartPatchFallback`), the round still emitted `RestartImagesPatched` with 0.
  Now that round emits `RestartServers`, "No outdated pod could be patched in place:
  every one deleted at once".

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok.
- New tests in `restarts_inplace_test.go`, built on the verifying agent's tests;
  each fails on master's `restarts.go`:
  - `TestServersImageConflictDoesNotEndTheRound`;
  - `TestSidecarPodGoneIsNotPatched`;
  - `TestServersImageAllFallbackEvent`.
