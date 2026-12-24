# 81 — The upgrade of a StatefulSet-mode Tenant: a test and the guide

Date: 2026-12-24. Review 19, finding F6 (tests) and section 4 (what the removed
mode leaves). No Operator code changes.

#94 (note 73) removed the StatefulSet restart mode. Its test of a Tenant an
older Operator left in that mode, the golden "statefulset annotation from an
older Operator", could not fail: the bench's StatefulSets carried the new
Operator's own template, so there was nothing to restart, and the claim "no
pod restarted" held by construction. On a real upgrade the template differs
in the sidecar image. The review ran it in kind (Operator `.17` → `.19`, a
Tenant of 8 servers in the mode, a roll caught on 2 of them):

- `.19` waited 67 s: the StatefulSet controller finished the `.17` roll while
  the StatefulSets were still on `RollingUpdate`, then health went green;
- it wrote each pool StatefulSet once, template and `OnDelete` together;
- class `Sidecar`: the sidecar was patched into the 8 pods one at a time; pod
  UIDs unchanged, `minio` 0 restarts, `sidecar` 1.

## What changed

- **`TestSyncModes`**, new scenario "statefulset annotation from an older
  Operator with its sidecar" (`olderOperatorLeft`): the pool StatefulSets on
  `RollingUpdate` without a target, their template and every pod on an older
  sidecar image (`sidecar:v0`), no restart in the Tenant's status. Its golden
  shows the pre-pull of the new sidecar, one write of the StatefulSet, four
  `RestartSidecarPatched` and no pod deleted. `olderOperatorChecks` states the
  same in code, so a rewritten golden cannot drop it.
- **`fork/upgrade.md`, "From `.17` to `.18`"**: what happens to such a Tenant,
  step by step, with the measured wait; and the check for a StatefulSet left by
  an unfinished decommission (below).
- **Note 73**: the sentence "it restarts nothing" gets the correction: the
  sidecar is patched in place, MinIO restarts nothing.

## The StatefulSet an unfinished decommission leaves

In the mode, `.17` wrote `status.pools` without the removed pool
(`decomission.go`, `updatePoolStatus`) before it deleted the pool's
StatefulSet. If the Operator stopped between the two, or the delete failed,
the pool is in neither `spec.pools` nor `status.pools`, and
`checkForPoolDecommission`, which finds removed pools by comparing the two,
never sees it. `.17` behaved the same; no release picks it up. The guide gives
the two commands that compare the lists.

## What is not covered

The bench cannot roll pods, so a roll caught half way (pods on two revisions)
is not in the test; the kind run above is the evidence for it. An e2e test of
the upgrade from `.17` would need the `.17` images in the Kind CI and is left
out.
