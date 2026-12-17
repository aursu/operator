# 63 - release v7.1.1-aursu.13: the re-created StatefulSet's template, concurrent deletes

## Problem

Two restart paths of `.12`:
- a StatefulSet re-created for a new `podManagementPolicy` took the Tenant's
  template at once, before the pre-pull and the configuration check, so a pod
  re-created before the restart could start on a template MinIO refuses (review
  of #68 and #75, finding F1; [note 60](60-policy-edit-of-its-own.md) worked
  around it in the guide);
- an all-at-once restart deleted its pods one after another, so the servers
  deleted first waited up to 1-6 s longer for the last (issue #74, finding 1).

## Change

`v7.1.1-aursu.13` is `.12` plus PR #78:
- [note 61](61-recreated-statefulset-keeps-pod-template.md): with Operator-driven
  restarts a re-created StatefulSet takes the template of the newest
  ControllerRevision the deleted one left behind; the Tenant's template follows
  through the restart, checked first;
- [note 62](62-restart-pods-deleted-concurrently.md): the outdated pods of an
  all-at-once restart are deleted concurrently;
- both `Chart.yaml`, the Operator chart's values, `resources/base/deployment.yaml`,
  `install.md` and `upgrade.md` name the tag `v7.1.1-aursu.13`;
- `upgrade.md`: step 2.5 says the policy may change with the image again (an edit
  of its own only for Operators before `.13`), and "From `.12` to `.13`".

Nothing else changes:
- the default MinIO image stays aursu.16, so the Kind suite, its `same_image`
  digests and `tenant-hotfix-update` are as in `.12`;
- the CRDs and the ClusterRole do not change (the Operator already lists
  ControllerRevisions, `poolRevisions`);
- the base image pins of `Dockerfile.release` are still what their tags resolve
  to (`9-ubi-micro` `sha256:5a63da5c…`, `9.9-minimal` `sha256:96aef884…`; checked
  2026-12-17).

Moving from `.12` restarts no MinIO server: only the sidecar image changes, and
it is patched into the running pods one pod at a time.

## Why not the obvious alternatives

- **Ship the fix with the next MinIO server release (aursu.17).** Until then the
  guide's workaround (note 60) is the only protection, and it depends on
  people reading step 2.5. A release of its own costs one PR and one tag.
- **Only the F1 fix, the concurrent deletes later.** The deletes change a dozen
  lines on the same restart path, with their own tests; both close what the
  review and #74 left open.
