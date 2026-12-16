# 59 - release v7.1.1-aursu.12: the #74 fix alone

## Problem

With `.11`, a Tenant edit that changed `podManagementPolicy` together with the
image or the configuration restarted every server without the pre-pull and the
configuration check. `upgrade.md` asks for exactly that edit in step 2.2, so an
upgrade that follows the guide took that path (issue #74, finding 2; the cause
and the fix are in [note 58](58-recreated-statefulset-adoption.md), PR #75).

## Change

`v7.1.1-aursu.12` is `.11` plus PR #75:
- both `Chart.yaml`, the Operator chart's values, `resources/base/deployment.yaml`,
  `install.md` and `upgrade.md` name the tag `v7.1.1-aursu.12`;
- `upgrade.md` says what `.12` changes, and has "From `.11` to `.12`".

Nothing else changes:
- the default MinIO image stays aursu.16, so the Kind suite, its `same_image`
  digests and `tenant-hotfix-update` (aursu.15 -> aursu.16) are as in `.11`;
- the CRDs and the ClusterRole do not change;
- the `9-ubi-micro` pin of `Dockerfile.release` (`sha256:5a63da5c…`) is still
  what the tag resolves to (checked 2026-12-16; the next weekly rebuild is on
  Sunday 2026-12-20).

Moving from `.11` restarts no MinIO server: only the sidecar image changes, and
it is patched into the running pods one pod at a time.

## Why not the obvious alternatives

- **Wait for the aursu.17 server release and ship the fix with it.** Until then,
  every upgrade that follows the guide skips the check that keeps a refused
  configuration from reaching every server at once. A release of its own costs
  one PR and one tag.
- **Take the other open Operator items into this release** (the dead
  `MINIO_CONSOLE_TLS_ENABLE` in `resources/base/deployment.yaml`, the CRD
  reference). They are harmless or documentation only; a release that carries
  one fix is easier to check and to roll back.
- **Wait for an independent review of #75.** The change is 57 lines with tests
  on every axis it branches on, five mutations, and the full Kind suite. An
  independent review of it and of #68 (the configuration check, not reviewed on
  its own) is planned after this tag; what it finds goes into the next release.

Finding 1 of #74 (the restart window on TopoLVM) is not in this release: its
cause is outside the Operator's code, and a measurement decides what, if
anything, the Operator does about it.
