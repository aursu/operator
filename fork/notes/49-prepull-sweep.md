# 49 - pre-pull pods exist only while the status says PrePulling

Date: 2026-12-10. Review 08, items 1.1 (1) and 1.1 (2), plus two defects the
review missed (M1, M2 of its verification). In `.9`, agreed by Alexander.

## Background

Before an image change, the Operator pulls the new image on every node that
runs a pod of the tenant (note 31). For that it creates one short-lived pod per
node (`<tenant>-prepull-<target>-<node>`), and only once all of them have pulled
does it write the pool templates. The pods ask for 100m CPU and 128Mi per image,
so under a namespace ResourceQuota they take room (note 42).

Note 42 made the pods go when the pre-pull ends: `setRestartStatus` deleted them
*after* a successful write that took the phase away from `PrePulling`, or to
another target. A second delete followed every template write. That rule has two
gaps, and each of them leaves a pod behind:

- **The delete came after the status write.** When the write succeeded and the
  delete failed (any API error), the sync was retried. But the stored phase was no
  longer `PrePulling`, so the condition never held again, and the pods stayed until
  the next template write, the tenant's deletion, or the opt-out. A tenant held for
  hours, or taken back to its old image, kept them that long. (1.1 (1), new in #54.)
- **The rule only knew pods the status knew.** The pods are created first and
  `PrePulling` is written after. When that write failed, or when the quota refused
  the pod of the third node after two had been created, the status never said
  `PrePulling`. (1.1 (2), and M2; both in the released `.8`.)

M2 is the serious one. Take a namespace quota with room for some pre-pull pods but
not one per node, and an image tag that does not exist, which is the ordinary
mistake:

1. the first pods are created and the next is refused. The status goes `Failed`
   (`RestartPrePullRefused`) without ever having been `PrePulling`;
2. the pods that got in wait in `ImagePullBackOff`: `Pending`, holding the quota;
3. the user fixes the tag. Nothing deletes the old pods, so the pre-pull of the
   corrected image is refused by the quota they hold, on every retry.

The restart to the corrected image never starts until someone deletes the pods by
hand or raises the quota.

A third defect came with the old rule (M1, new in #54). A pre-pull replaced by
another one went like this: the start of `syncRestarts` deleted the old target's
pods, the new target's pods were created, and then the write of `PrePulling` for
the new target saw "the target changed" and deleted the pods it had just created.
One round of pods was wasted, a few seconds each time a pending image change was
replaced.

## What changed

One rule, in one place. **Pre-pull pods exist only while `status.restart` says
`PrePulling`** (with one exception found later, see "Corrected" at the end). `setRestartStatus` deletes the tenant's pre-pull pods *before* a
write that:
- enters any phase other than `PrePulling`, and
- changes the phase, or the target, or writes the first restart status.

```
if phase != PrePulling && (old == nil || old.Phase != phase || old.Target != view.target) {
	deletePrePullPods(tenant)   // an error returns before the write
}
writeTenantStatus(...)
```

- **Delete first.** If the delete fails, the status stays what it was and the sync
  returns the error. The next sync takes the same branch again and does both.
- **Pods the status never knew** are covered because the condition looks at where
  the status goes, not where it was: a write of `Failed`, `Done`, `Blocked` or
  `Applying` takes any pre-pull pods with it.
- **M1** goes because a write of `PrePulling` for a new target no longer deletes.
  The old target's pods still go at the start of `syncRestarts`, as before.
- The delete after the template write is gone. The status write that follows it
  enters `Applying` or `Blocked`, which deletes under the rule.

## What it costs

One `DeleteCollection` per change of phase or target, and none in an idle sync:
the early return when the status is unchanged comes before it. In the 18 traces of
`TestSyncModes` that is 16 calls more and 3 fewer (the duplicate after the
template write).

Under a quota too tight for one pod per node, the first refused round is now swept
once. So a pre-pull that has to go in waves takes one more retry (60 s) than
before. It no longer gets stuck.

## Tests

`restarts_prepull_sweep_test.go`, `TestPrePullPodsGoWhateverTheStatusKnew`. All
four cases fail on master and pass with the change:

| Case | On master | Now |
|---|---|---|
| a delete that fails while the restart is held | status `Blocked`, 2 pods stay | status stays `PrePulling` until the delete succeeds; then `Blocked`, 0 pods |
| the write of `PrePulling` fails, then the Tenant goes back | `Done`, 2 pods stay | `Done`, 0 pods |
| a pre-pull replaced by another | 0 pods of the new target | 2 pods of the new target, 0 of the old |
| a partial pre-pull refused by the quota, then the tag fixed | `Failed` after 8 syncs, the bad pod holds the quota | templates written; no pod left |

`TestPrePullPodsGoWhenThePrePullEnds` and `TestClearRestartStatus` (note 42) pass
unchanged.

`TestSyncModes`: 10 golden files change. They gain the `DeleteCollection` lines
described under cost and lose the duplicate; nothing else changes. The previous PR
made the bench carry out a `DeleteCollection` (note 48), so the traces show the
pods going.

Mutation check (`mutate-r08-2.sh`, KB): 7 of 7 caught. The seven mutations: the
delete also on entering `PrePulling`; skipped when there was no status; skipped
on a change of phase; skipped on a change of target; removed; moved after the
write; and the start-of-sync delete of a replaced target removed.

## Why not the obvious alternatives

- **Only move the delete before the write, keeping note 42's condition** (the
  review's first half). It closes the failed delete and nothing else. The pods of
  1.1 (2) and M2 were never known to the status, and a condition on the old phase
  never sees them.
- **Write `PrePulling` before creating the pods** (the review's second half). When
  the quota refuses the create, the status would go `PrePulling` -> `Failed` on
  every 60 s retry, with a `RestartPrePulling` and a `RestartPrePullRefused` event
  each time. It would also say `PrePulling` while no pod exists.
- **Remove the deletes at the start of `syncRestarts` and after the template
  write** (the review). The start-of-sync delete is what clears a replaced target
  before the new pods are created, and it has to stay. The one after the template
  write could go only together with this rule.
- **Delete whenever the phase is not `PrePulling`, in every sync.** That is an API
  call per sync per tenant. The pre-pull pods deliberately carry no tenant label
  that the pod informer watches, so "are there any" cannot be answered from the
  cache for free.

## Left open

A first write of `PrePulling` that fails, followed at once by the opt-out
(`v1.min.io/restarts: statefulset`), leaves the pods until the tenant is deleted.
`clearRestartStatus` returns early when there is no restart status. That takes
three coincidences, so it is not handled here.

## Corrected (review 10, 2026-12-10)

The rule holds for every change of phase or target, but not between two retries
of the same target that stays `Failed`. Under a quota with no room for one
pre-pull pod per node, the first refused round is swept, because the status
enters `Failed`. The next retry creates the pods that fit again. The status stays
`Failed`, so nothing deletes them, and they stay until the next retry or until the
Tenant changes.

That is what lets a valid image get through such a quota in rounds:
- the pods that fit pull and end, and their quota is free again;
- the next retry creates the rest.

Sweeping on every `Failed` would loop for ever. With a wrong tag the pods that stay
hold no more quota than the same tag holds in `PrePulling`, and they go with the
user's fix. So the code stays as it is, and `install.md` now says how it behaves.
The case under "Left open" is in the backlog, together with another one of the
same kind (the first write of `PrePulling` failing, then the Tenant going back at
once).
