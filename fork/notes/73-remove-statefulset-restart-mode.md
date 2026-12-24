# 73 — The StatefulSet restart mode is gone

Date: 2026-12-22. This is decision O4 by Alexander (2026-12-22): remove the
mode instead of keeping it as upstream's ("why keep a corpse in the closet").

## Problem

Since note 22 the Operator restarts a tenant's pods itself, with the pool
StatefulSets on `OnDelete`. The annotation `v1.min.io/restarts: statefulset`
kept upstream's way as an opt-out: the StatefulSet controller rolled the pods
(`RollingUpdate`). Note 48 split `syncHandler` by restart mode behind an
interface, `restartMode`. The opt-out had known defects, upstream's as well:

- its system-configuration pod deletion could never run (note 48);
- a removed pool's StatefulSet was deleted before the remaining servers
  restarted without it (documented in `.11`);
- it ran no configuration check, no pre-pull, no in-place patch.

Review 10 called the interface "a leaky abstraction". Nobody needs the mode:
the default restarts the same pods, with the checks.

## What

- `pkg/controller/restart_mode.go` is deleted: the `restartMode` interface,
  `operatorRestarts` and `statefulSetRestarts`.
- `syncHandler` calls the steps directly:
  - `initializePools` keeps a pool added to an initialized tenant uninitialized
    until the restart (it was `operatorRestarts.newPool`);
  - `updatePools` no longer writes a template or deletes pods for the system
    configuration;
  - the new `finishRestarts` is the former `operatorRestarts.afterUpdate`:
    `syncRestarts`, then the expansion's pools marked initialized and the
    removed pools deleted.
- `checkForPoolDecommission` only returns the removed pools, and loses its
  credentials argument.
- `Tenant.RestartsByOperator` is gone: the pool StatefulSets are always on
  `OnDelete`.
- Dead with the mode, and deleted:
  - `restartInitializedPool`, `getSystemCfgFromStatefulSet`,
    `DeletePodsByStatefulSet`;
  - `poolSSMatchesSpec` and its test (`pools_test.go`, 1149 lines);
  - the statuses `Updating MinIO Version`, `Different versions across MinIO
    Pools` and `Restarting MinIO`;
  - the golden traces of the mode.
- **A tenant that still has the annotation.** The Operator ignores it and says
  so once per tenant and Operator process, with a Warning event
  `RestartsAnnotationIgnored`. The constants stay for that check.
- **Its StatefulSets.** An older Operator left them on `RollingUpdate` without
  a restart target. The Operator takes them over as it takes over an upstream
  tenant: it writes `OnDelete` and the target. The pods already run the
  Tenant's template, so it restarts nothing. (Corrected in note 81: after an
  Operator upgrade the template differs in the sidecar image, so the sidecar
  is patched into each pod in place; MinIO still restarts nothing.)
- The comment in `pool-recreate.go` names the KES StatefulSet: since the pools
  lost the mode, it is the only path where the template is written before the
  policy is checked. `recreateStatefulSetForPolicy`'s `specSettled` argument
  stays for it.
- Docs:
  - `fork/install.md` and `fork/upgrade.md` (2.3, 2.4, the aursu.16 note) say
    the annotation had its effect up to `v7.1.1-aursu.17` and has none now;
  - the `currentState` example in the CRD reference is `Restarting MinIO Pods`;
  - the "From `.17` to …" entry comes with the release.

## Why not the obvious alternatives

- **Keep the mode as upstream's, documented.** It keeps a second path through
  every sync, with defects that are known and will not be fixed. Every
  change to restarts has to be thought twice.
- **Fix the mode** (make pool removal wait, as the default does). It would
  rebuild Operator-driven restarts inside the StatefulSet controller's rolls,
  for a mode no one is known to use.
- **Refuse a tenant with the annotation.** That stops the sync of a tenant
  that runs fine; a Warning is enough, and removing the annotation is the
  owner's choice.
- **Collapse the interface and keep the code paths.** With one
  implementation the interface is noise (no abstraction without a second
  implementation).

## Tests

On the build host in `golang:1.27.5`:

- `go build ./...`, `go vet ./...` and `go test ./...` pass;
  `golangci-lint` v2.15.0 reports 0 issues, `gofmt` is clean, and
  `make regen-crd-docs` leaves `docs/tenant_crd.adoc` as committed;
  `shellcheck` passes on `testing/operator-restarts.sh`.
- **`TestSyncModes` golden traces.**
  - The 13 traces of the default mode are unchanged, byte for byte, through
    the refactoring.
  - A new scenario, "statefulset annotation from an older Operator", takes a
    running tenant whose StatefulSets an older Operator left on
    `RollingUpdate` without a target, and sets the annotation.
  - The trace shows one StatefulSet update, one `RestartsAnnotationIgnored`
    Warning, `RestartTargetRecorded … no pod needs a restart`, and no pod
    deleted.
- **e2e `testing/operator-restarts.sh` (kind, in CI).** It used to switch the
  tenant to `RollingUpdate` and roll an image. Now it sets the annotation and
  expects the Warning event, every StatefulSet still on `OnDelete`, the same
  pod UIDs 20 s later, and a healthy tenant.
