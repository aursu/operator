# 20 - a pool's StatefulSet is re-created for podManagementPolicy, without a MinIO restart

Date: 2026-12-06, revised 2026-12-07 after two reviews (the re-create could
leave a tenant of several pools on two pod templates for good; the pool's
status was found by its index in the spec; a blind update could strip a
terminating StatefulSet's orphan finalizer).

## What

1. When a Tenant's `spec.podManagementPolicy` differs from a pool's
   StatefulSet, the Operator deletes the StatefulSet with orphan propagation
   (`pkg/controller/pool-recreate.go`): the pods, their volumes and claims
   stay. The next sync creates the StatefulSet again from the Tenant (the
   existing "Deploying pool" path) and it adopts the pods. Event
   `StatefulSetRecreated` on the Tenant. A StatefulSet the Tenant does
   not control is left alone. With Operator-driven restarts the created
   StatefulSet takes the template its pods run, from the deleted one's
   newest ControllerRevision, and the Tenant's template follows through the
   restart (since `.13`, [note 61](61-recreated-statefulset-keeps-pod-template.md)).
2. **Only when the new StatefulSet is the old one with another policy**, so
   that its pods are adopted with the same revision and nothing restarts:
   - the update the sync has just sent left the StatefulSet's generation as
     it was - its pod template is already the Tenant's. A pending template
     change (a new image, a new sidecar) is applied by the normal update
     first; the policy follows on the next sync;
   - its replica count is the Tenant's (the create path would apply a changed
     `servers`, which the update path only warns about);
   - its pod template has no legacy `v1.min.io/zone` label (the update path
     carries it over, the create path does not: a new revision).

   Otherwise a Warning event `StatefulSetNotRecreated` says why, and the
   StatefulSet keeps its policy.
3. Every pool whose policy differs is deleted in the same sync; the sync then
   stops before the PVC, user and bucket steps and requeues, and the next one
   creates them all.
4. A missing StatefulSet of a pool whose status is already `PoolInitialized`
   is a re-creation, not an expansion: the pool keeps `PoolInitialized`,
   `addingNewPool` stays false, no restart of the other pools. Event
   `PoolRecreated`. This covers the Operator's own re-creation and a
   StatefulSet deleted by hand with `--cascade=orphan`. **The status entry is
   found by the StatefulSet's name** (`poolStatusOf`), not by the pool's index
   in the spec: a pool added to the spec gets its entry appended at the end of
   the status, wherever it is in the spec. The same lookup is used in the
   create path, the update and in-place update paths (`NewPool`'s pool status),
   and the loop that marks pools initialized and restarts MinIO for a new one
   (with the index, a pool inserted second-to-last made the Operator restart
   MinIO through a pod of the new pool, which failed on every sync).
5. KES: its StatefulSet takes the Tenant's policy too, and was updated with
   the whole object, which the API refuses for a new policy - every sync
   failed. The update now keeps the live policy, and a new one re-creates the
   KES StatefulSet the same way (1, 2).
6. After a successful in-place update the Operator writes every pool's whole
   StatefulSet; it now keeps the live policy there as well.
7. **No update of a StatefulSet that is being deleted.** The in-place update
   path and the KES update wrote a fresh object without finalizers and without
   a resourceVersion; on a StatefulSet that is being deleted with orphan
   propagation that removes the `orphan` finalizer, the StatefulSet goes at
   once and its pods are garbage-collected with it. Both now wait (requeue)
   while the StatefulSet is being deleted, and send the live
   resourceVersion and finalizers, so a stale cache gives a conflict.

## Why

### The policy change was silently ignored

`spec.podManagementPolicy` is immutable in a StatefulSet. On a mismatch the
pool update copies only `Spec.Template` and `Spec.UpdateStrategy` into a copy
of the existing StatefulSet (`main-controller.go`, the update loop), so the
policy never reached it: no error, no event, no status. `poolSSMatchesSpec`
kept seeing the difference, so every sync sent a no-op update of the
StatefulSet. Seen on a test cluster: a 7 x 2 tenant changed from
`OrderedReady` to `Parallel`, the StatefulSet stayed `OrderedReady`, the
tenant stayed `Initialized`/green, the Operator logged nothing.

### Why the policy matters: the window of "all pods at once"

The upgrade guide shortens the window by deleting all pods of a tenant at
once. That gives "the start-up time of one server" only with `Parallel`.
With `OrderedReady` the StatefulSet creates the pods again one at a time,
each when the previous one is Running and Ready, and MinIO serves when every
erasure set has enough servers. Measured on a test cluster (7 workers), the
upgrade from upstream Operator 6.0.3 and MinIO to `v7.1.1-aursu.6` and
aursu.9, all pods deleted at once, reads failing:

| Tenant | `OrderedReady` | `Parallel` |
|---|---|---|
| 1 pool, 7 servers x 2 drives (one set of 14, EC:4: 5 servers for quorum) | 46.7 s (a pod every ~9 s) | 22.6 s |
| 2 pools, 6 servers x 1 drive (sets of 6, EC:3: 3 servers per pool) | 27.7 s | - |

About 5 s of every pod's ~9 s is the sidecar readiness probe
(`initialDelaySeconds: 5`, `periodSeconds: 1`), which `OrderedReady` waits
for before the next pod and the Service waits for before it sends traffic.
That delay is a separate change, not this one.

A tenant created by the Operator gets `Parallel` (the default); tenants
created with `OrderedReady` (for instance by the old tenant chart) keep it,
and before this change could not leave it without deleting the StatefulSet
by hand.

### Deleting the StatefulSet by hand restarted MinIO on multi-pool tenants

The way out without this change - `kubectl delete sts --cascade=orphan`, the
Operator creates it again - has a trap. The create path marked the pool
`PoolCreated` and set `addingNewPool`; for any pool after the first,
validation then called `restartInitializedPool`, as for an expansion: a
restart of all MinIO servers through the admin API, and the tenant held in
`Restarting MinIO` (the sync returns `MinIO is restarting` until the health
check passes, up to 5 minutes). Measured on the 2-pool tenant above, the
StatefulSet of `pool-1` deleted with `--cascade=orphan`, policy unchanged:
operator `Deploying pool pool-1`, `'...' was restarted`; MinIO `Restarting on
service signal`; reads failed for 2.6 s; the pods were the same 12. For the
first pool (and a 1-pool tenant) nothing restarted: there is no initialized
pool before it.

The servers of the other pools already have the re-created pool in their
arguments - it was part of the cluster. Nothing needs a restart.

### Why the re-create waits for the template

The first version deleted the StatefulSet as soon as the policy differed, and
the create path builds the new one from the Tenant as a whole. On a tenant of
several pools with the policy and the image changed in one edit (what the
upgrade guide does), that re-created pool-0 with the new image while pool-1
still had the old one; every later sync then stopped at the check that all
pools run the same image (`StatusInconsistentMinIOVersions`), before the loop
that would have updated pool-1. Re-creating only a StatefulSet whose template
already is the Tenant's makes the create path rebuild the same template: the
pools stay on one image whatever order things happen in.

"Already the Tenant's" is the generation, not a comparison of the specs:
`poolSSMatchesSpec` compares the expected spec with the live one, which the
API server has filled with defaults, so it practically never matches and the
update path sends an update on every sync. An update that changes nothing
leaves `metadata.generation` as it was; one that changes the spec raises it.

### Why the status by name

`tenant.Status.Pools[i]`, `i` the pool's index in the spec, is the pool's own
entry only while the spec and the status list the pools in the same order.
Spec `[A, B]` changed to `[A, C, B]`: the status becomes `[A, B, C]` (C
appended), and the first version took B's `PoolInitialized` for C's - an
expansion without the restart the other servers need to learn the new pool.

## Alternatives

- **Re-create from a copy of the live StatefulSet** (only the policy
  changed): the delete with orphan propagation finishes asynchronously, so
  the copy would have to be kept somewhere between two syncs; and a
  StatefulSet deleted by hand still comes back through the create path.
  Waiting until the live template is the Tenant's gives the same result with
  the existing create path.
- **Refuse the policy change while anything else is pending**, and ask for a
  second edit: the generation check does that by itself, one sync later.

## Tests

- `pkg/controller/pool-recreate_test.go`: `TestPoolStatusOf` (a pool inserted
  mid-list finds its own entry, not its neighbour's; the entry is written into
  the tenant), `TestPoolRecreated`, `TestStatefulSetRecreateBlocker` (replica
  count, zone label), `TestRecreateStatefulSetForPolicy` with the client-go
  fake clientset - same policy: nothing; template just updated: wait; blocked:
  a warning, no delete; settled: one delete with orphan propagation and the
  StatefulSet's UID as precondition, the event; not controlled by the Tenant:
  nothing; already being deleted: wait, no second delete; already gone: wait,
  no event.
- Kind, `testing/pool-recreate.sh` (CI job `test-pool-recreate`): a tenant of
  two pools (the second added as an expansion); `Parallel` -> `OrderedReady`
  alone: both StatefulSets re-created, the same 8 pods with the same restart
  counts, no MinIO restart by the Operator; the second pool's StatefulSet
  deleted by hand with `--cascade=orphan`: the same; then `OrderedReady` ->
  `Parallel` together with an image change in one edit (the test image by
  digest: an image change for the Operator, the same binary for MinIO): both
  StatefulSets `Parallel`, all 8 pods on the new image, no image
  inconsistency, tenant `Initialized`.

## Not covered

- Other StatefulSet fields that cannot change in place
  (`volumeClaimTemplates`, `serviceName`, `selector`): still copied over or
  ignored as before. Re-creating for `volumeClaimTemplates` would not resize
  existing claims and needs its own design.
- `poolSSMatchesSpec` still compares fields the update does not apply, so
  the update path still sends an update on every sync (a no-op for the API).
- A pool inserted mid-list in the spec: MinIO's own handling of a pool order
  that differs from the servers' arguments is not checked here; this note
  only makes the Operator treat it as the expansion it is.
- A Tenant image edit in the seconds between the delete and the create gives
  the re-created pool the new image while the other pools keep the old one;
  the sync then stops at the image consistency check, as with a StatefulSet
  deleted by hand on `.6`.
- KES tenants have no Kind test here; the KES path is covered by reading.
