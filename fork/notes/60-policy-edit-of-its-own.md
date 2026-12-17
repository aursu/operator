# 60 - `podManagementPolicy` in an edit of its own

Date: 2026-12-17. The code fix is [note 61](61-recreated-statefulset-keeps-pod-template.md)
(`.13`); step 2.5 is needed only for Operators before it.

## Problem

An independent review of PRs #68 (the configuration check) and #75 (the
adoption wait, note 58) found a gap that both leave open. A StatefulSet that the
Operator re-creates for a new `podManagementPolicy` (note 20) is created from the
Tenant (`tenant_sync.go`, `statefulsets.NewPool`), so it carries the Tenant's
pod template at once. With Operator-driven restarts the new template should
reach a StatefulSet only through `writePoolTemplates`, after the pre-pull and
the configuration check (note 54). When the policy and the image or the
configuration change in one edit, the template is on the StatefulSet before the
check, under `OnDelete`, with no target annotation.

Note 58 left this as "seconds to a minute". That holds only when the check
passes and nothing blocks. The template stays unwritten for as long as:

- the check refuses the configuration (until the Tenant changes);
- the check cannot run (retried every minute);
- the pre-pull cannot finish;
- a blocker holds (`TenantNotHealthy`, `KESNotReady`).

A pod that is re-created in that time, by a drain, an eviction or a lost node,
starts on the new template:

- **The check refused:** the pod runs a refused template, and every later sync
  returns at the refused-target check (`restarts.go`, `!view.written`). The
  Operator never acts on it.
- **The tenant is yellow when the restart is due:** the pod cannot join the old
  servers, so the tenant stays yellow. `brokenPods` counts only outdated pods,
  and this pod is class `None`. So `holdingWrite` keeps `TenantNotHealthy`, and
  the restart stays `Blocked`. The exemption for servers split between revisions
  exists only on the written path.

Either way the state ends only with a Tenant edit. In an upgrade from upstream
the template always changes together with the policy, because the fork's
template differs from upstream's. Step 2.2 of `upgrade.md` asked for exactly
that edit.

## Confirmed

Unit probes on the restart bench (fake client) at `v7.1.1-aursu.12`
(`e3102225`), run on the build host with Go 1.27.5:

| Case | 4 syncs | Control: template written |
|---|---|---|
| configuration change, one pod re-created on the new template, not Ready, tenant yellow | `Blocked` `TenantNotHealthy`, 0 pods deleted, StatefulSet not written | `Applying`, 3 old pods deleted |
| the same, image change | `Blocked`, 0 deleted | |
| the same, the new pod in `CrashLoopBackOff` | `Blocked`, 0 deleted | |
| the check refuses, then a pod comes back on the refused template | `Failed`, 0 writes in 3 syncs; the StatefulSet carries the refused template | |
| the check passes, the tenant is yellow | `Blocked`, the new template on the StatefulSet | |

The released suite (`./pkg/controller/...`, `./pkg/restarts/...`) passes on the
same tree.

## Change

Documentation only, until the code is fixed:

- `upgrade.md`, new step 2.5: change the policy in an edit of its own, while no
  other change of the pod template is pending. The re-created StatefulSet then
  has the template its pods run, and nothing restarts (`RestartTargetRecorded`).
  - On the fork's Operator: the policy first, then the image or the
    configuration.
  - From upstream: keep the policy, set the Tenant's field to what the
    StatefulSets have now, and change the policy after the upgrade.
  - From upstream, for a pool `OrderedReady` with a probe that holds the restart
    (`OrderedReadyWithProbe`): the policy stays in the same edit. Then do not
    drain or evict the tenant's nodes until `RestartDone`, and fix the Tenant at
    once if the check refuses.
- `upgrade.md`, step 2.2 and "From `.11` to `.12`": point to 2.5.
- Note 58: its "Left as it is" and the rejected "tell the guide" alternative
  are marked corrected.

## Why not the obvious alternatives

- **Fix the code now:** re-create the StatefulSet with the template its pods run
  (from their ControllerRevision), so that the new template arrives only through
  `writePoolTemplates`. This is the fix. It changes the re-create path of note
  20 and needs its own tests, including the probes above as regression tests.
  It goes into the next release. The guide is wrong today, and correcting it
  costs nothing.
- **Leave the guide as it is, because two events must coincide.** In an upgrade
  from upstream the template always changes with the policy. A drain during a
  maintenance window, or a check that refuses on the first run of an existing
  configuration, is not rare.
