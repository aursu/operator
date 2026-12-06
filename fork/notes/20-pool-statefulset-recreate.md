# 20 - a pool's StatefulSet is re-created for podManagementPolicy, without a MinIO restart

Date: 2026-12-06.

## What

1. When a Tenant's `spec.podManagementPolicy` differs from its pool's
   StatefulSet, the Operator deletes the StatefulSet with orphan propagation
   (`pkg/controller/pool-recreate.go`): the pods, their volumes and claims
   stay. The next sync creates the StatefulSet again from the Tenant (the
   existing "Deploying pool" path) and it adopts the pods - same name,
   selector and template, so the same revision and no restart. Event
   `PoolStatefulSetRecreated` on the Tenant. A StatefulSet the Tenant does
   not control is left alone.
2. A missing StatefulSet of a pool whose status is already `PoolInitialized`
   is a re-creation, not an expansion: the pool keeps `PoolInitialized`,
   `addingNewPool` stays false, no restart of the other pools. Event
   `PoolRecreated`. This covers the Operator's own re-creation (1) and a
   StatefulSet deleted by hand with `--cascade=orphan`.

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

## Tests

`pkg/controller/pool-recreate_test.go`: `TestPoolRecreated`;
`TestRecreatePoolStatefulSet` with the client-go fake clientset - same policy:
nothing; `OrderedReady` <-> `Parallel`: one delete with orphan propagation
and the StatefulSet's UID as precondition, the event; not controlled by the
Tenant: nothing; already being deleted: wait, no second delete; already gone:
not an error.

Not yet run on a cluster with a build of this branch (the measurements above
are from `v7.1.1-aursu.6`, with the StatefulSet deleted by hand).

## Not covered

- Other StatefulSet fields that cannot change in place
  (`volumeClaimTemplates`, `serviceName`, `selector`): still copied over or
  ignored as before. Re-creating for `volumeClaimTemplates` would not resize
  existing claims and needs its own design.
- `poolSSMatchesSpec` still compares fields the update does not apply; with
  the policy handled, the remaining no-op updates are for those fields only.
