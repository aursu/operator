# 58 - a re-created StatefulSet's pods are adopted before the restart is decided

Date: 2026-12-16. Issue #74, finding 2. Found on a live upgrade from
`v7.1.1-aursu.6` to `v7.1.1-aursu.11`.

## What happened

Tenant B had two pools, `podManagementPolicy: OrderedReady`, MinIO aursu.9. One
Git edit set `spec.image` to aursu.16 and `podManagementPolicy: Parallel`, as step
2.2 of `upgrade.md` asks. The Operator `.11` emitted:

```
10:08:11  StatefulSetRecreated   (pool-1, pool-0) deleted to be re-created ...; pods kept
10:08:16  PoolRecreated          (pool-1, pool-0) re-created; no restart
10:08:17  RestartTargetRecorded  Target 14d365cacae2801e recorded; no pod needs a restart
10:08:23  RestartServers         Every outdated pod deleted at once (class Servers, ...)
```

There was no `RestartPrePulling` and no configuration check. The new pods pulled
the image themselves, and a configuration MinIO refuses would have reached every
server at once: the check of note 54 exists for exactly that.

## Why

1. With Operator-driven restarts `updatePools` writes no template:
   `operatorRestarts.writeTemplate` returns the live StatefulSet, and
   `syncRestarts` writes the templates after the pre-pull and the check
   (`restart_mode.go`). So the StatefulSet's generation does not change, and
   `recreateStatefulSetForPolicy` sees the spec "settled" while the image change
   is still pending. Note 20's "the re-create waits for the template" holds only
   for the StatefulSet restart mode, where `updatePools` writes the template.
2. The next sync's create path (`ensurePools`, `statefulsets.NewPool`) builds
   the StatefulSet from the Tenant: the new template, written without a check.
   It sets no target annotation.
3. `syncRestarts` ran before the StatefulSet controller had adopted the pods.
   `poolPods` takes only the pods the StatefulSet controls, so it found none:
   no pod state, class `None`. On that class the sync validates nothing, pulls
   nothing and checks nothing; it wrote the target annotation and emitted
   "no pod needs a restart".
4. Once the pods were adopted, every StatefulSet had the template, the strategy
   and the target annotation, so `view.written` was true. That path only
   applies the restart: class Servers, every pod deleted at once.

Step 3 is the defect. Steps 1 and 2 are only harmless when step 3 waits: a
StatefulSet that carries the new template and no target annotation is not
"written", so a sync that sees its pods takes the normal path.

## What changed

`syncRestarts` first asks `podsNotAdopted`. While a pod of a pool is waiting for
its StatefulSet to adopt it, the sync records nothing and comes back in a
second (`restarts.go`). After the adoption the sync sees the pods on their old
revision, the class of the change, and no target annotation, so it goes the
way of any template change: validation, pre-pull, the configuration check (for
the classes ServersImage and Servers), the write, and then the restart.

A pod counts as waiting only if the StatefulSet controller will adopt it, so the
wait always ends:
- its labels match the pool's selector, and its name is `<StatefulSet>-<n>`
  (the controller adopts only its own members);
- it is not being deleted (a pod being deleted is not adopted);
- it has no controller, or its controller is a StatefulSet of the same name
  with another UID: the one just deleted, whose reference the garbage collector
  is removing.

A pod with matching labels that another controller owns, or with another name,
holds nothing. The wait is short: in the issue's events the pods were adopted
within 7 s of the re-creation (`PoolRecreated` 10:08:16, `RestartServers`, which
needs them adopted, 10:08:23).

The ControllerRevisions are orphaned and adopted too. The StatefulSet
controller adopts the revisions before it claims the pods, in the same sync, and
`poolRevisions` reads them from the API when the cache has not got them yet.

The comment of `pool-recreate.go` now says what each restart mode does.

## Alternatives

- **Re-create only once the template is written** (compare the templates, not
  the generation, under Operator-driven restarts). Then the restart runs with
  the old policy: an `OrderedReady` StatefulSet brings the servers back one at a
  time, waiting for each to be Ready, which is the long window step 2.2 sets
  `Parallel` to avoid (note 20, "the window of all pods at once"). Rejected.
- **Re-create with the old template, write the new one afterwards.** The old
  StatefulSet is gone after the orphan deletion. Its template would have to be
  kept between syncs, and the adoption would still have to be waited for:
  classifying pods before it gives class `None` whatever the template. The
  wait is the part that matters, and it is enough on its own. Rejected.
  **Corrected 2026-12-17:** the wait was not enough on its own, and the old
  template is not gone: the deleted StatefulSet's ControllerRevisions stay,
  orphaned with the pods. `.13` re-creates with the newest of them
  ([note 61](61-recreated-statefulset-keeps-pod-template.md)).
- **Tell the guide to change the policy as its own step.** The code must be
  safe for any edit the Tenant accepts. Rejected; `upgrade.md` unchanged.
  **Corrected 2026-12-17:** the guide does so now, until the code is safe
  ([note 60](60-policy-edit-of-its-own.md)).
- **Wait on the StatefulSet's status** (`status.replicas` equal to
  `spec.replicas`). A pod missing for another reason (deleted and not created
  again yet) would hold the restart, and an unrelated count could match before
  the adoption. Rejected: the pods' own controller reference says it directly.

## Left as it is

From the re-creation to the write, the new StatefulSet already carries the new
template under `OnDelete`. A pod that dies in that window (the adoption, the
pre-pull, the check: seconds to a minute) comes back on the new template before
the check. It is two coincidences (a pod dying while the policy and the
template change together) and the restart that follows brings every pod to the
same target. It is below the bar.

**Corrected 2026-12-17** ([note 60](60-policy-edit-of-its-own.md)): the window
is not bounded by seconds to a minute, and the restart does not always follow.
The template stays unwritten while the check refuses, cannot run, or the
pre-pull cannot finish, and while a blocker holds. A pod that comes back in that
window on a refused template is left as it is (the refused target returns
early); one that comes back on a template not yet checked keeps the tenant
yellow, and the restart stays `Blocked` (`TenantNotHealthy`). Both end only with
a Tenant edit. Unit probes confirmed all three cases. Fixed in `.13`
([note 61](61-recreated-statefulset-keeps-pod-template.md)).

Finding 1 of issue #74 (deleted pods kept until their grace period ends) is not
explained by the Operator's code. The data for it is asked for in the issue.

## Tests

`pkg/controller/restarts_recreate_test.go`, on the bench of
`restarts_servers_test.go`:
- `TestRecreatedStatefulSetWaitsForAdoption`: the pods without a controller, and
  with the deleted StatefulSet as their controller; a configuration change
  (class Servers) and an image change. Before the adoption, two syncs do nothing
  (no API call, no event, no status). After it, the configuration change goes
  `Validating`, then the write, then every pod deleted; the image change goes
  `PrePulling` with its event, nothing deleted or written.
- `TestRecreatedStatefulSetPolicyOnly`: the policy alone, the template
  unchanged: after the adoption the target is recorded and no pod is deleted.
- `TestPodsNotAdoptedIgnores`: a pod owned by a ReplicaSet, one being deleted,
  one named `<StatefulSet>-debug` and one of another pool hold nothing; an
  orphan member does.
- `TestStatefulSetMemberName`.

Without the change, both behaviour tests fail: the first sync before the
adoption writes the StatefulSet (the target recorded, the issue's 10:08:17).
Five mutations (no `owner == nil` case, no deleted-StatefulSet case, no skip of
deleting pods, no name check, the wait switched off) each fail a test.

The Kind test `testing/pool-recreate.sh`, step "Policy and image in one edit",
now also checks the events of the final restart target: a `RestartPrePulling`
for it, and no "Target ... recorded; no pod needs a restart". It reads them
from the Operator's log, not from the API. client-go's event recorder keeps
only the first 25 events of each type (`Normal`, `Warning`) per object, then
one in five minutes (`tools/record/events_cache.go`, `defaultSpamBurst`,
`defaultSpamQPS`, `getSpamKey`; v0.35.3), and the earlier steps of this test
emit more than 25 `Normal` events on the tenant. The first CI run of this PR
read the API: the Operator logged `RestartPrePulling` for the target, the API
had no such event, and the step failed.

Run on the build host in `golang:1.27.5`: `go build ./...`, `go vet`, `gofmt`,
`go test ./pkg/...` (all green), golangci-lint v2.15.0 with the repository's
configuration (0 issues); `shellcheck` and `shfmt -i 2 -s` on the script.
