# 19 - Pod disruption budgets for the tenant's pools

Date: 2026-12-06, revised 2026-12-07 after a review of the first version
(parity per pool, drive state, a second budget over the same pods, unhealthy
pods, the `disabled` annotation on a tenant that does not answer).

## Problem

Upstream removed the Operator's PodDisruptionBudgets in `0302787d`
"fix: remove PDB" (#2338, 2024-10-16, first in v7.0.0; `pkg/controller/pdb.go`
deleted). The pull request gives no reason ("Remove PodDistributionBudget");
a reviewer's question whether a tenant should not have one, and his warning
that the budgets of existing tenants are left unmanaged, got no answer.

Since then nothing limits voluntary evictions of a tenant's pods: a
`kubectl drain` of several nodes, a node-by-node Kubernetes upgrade run in
parallel, or the cluster autoscaler can stop more servers of a pool than its
erasure sets can lose, and objects become unreadable until the pods are back.

The budgets the upstream Operator v6 created stay on clusters upgraded from
it, owned by the Tenant, with nobody updating them. Their size was wrong for
servers with more than one drive: `minAvailable` = half of the servers + 1,
whatever the drives per server. A pool of 7 servers × 2 drives (one erasure
set of 14 drives, EC:4) got `minAvailable: 4`, so 3 servers could be evicted
at once: 6 drives of a set that can lose 4.

## Change

`pkg/controller/pdb.go`, called by the health check
(`updateHealthStatusForTenant`) right after a successful `StorageInfo`:

- **Layout from the tenant itself.** Per pool: the set size
  (`Backend.DrivesPerSet`), the parity of the standard storage class, and the
  largest number of drives one server holds in one erasure set, counted from
  `Disks` (`PoolIndex`, `SetIndex`, the server = the first label of the
  endpoint's host, i.e. the pod name). No assumption about how the server lays
  out sets.
- **Parity per pool.** The server reports one parity for all pools
  (`StandardSCParity`; `StandardSCParities` is never sent) - pool 0's default
  when no storage class is configured - and `StandardSCData[i]` = set size − that
  parity. A pool really writes with at most half its set
  (`cmd/erasure-object.go` of the server), so per pool: parity = min(reported,
  set size / 2), data = set size − parity. With no storage class configured that
  is exactly each set size's default.
- **Servers a pool can lose** = (parity − unavailable drives) / drives per
  server in a set (integer division); one drive less when data equals parity,
  where a write needs `data + 1` drives. **Unavailable drives** = the largest
  number, over the pool's sets, of drives that are not `ok` or are healing on
  servers whose pod is Ready: Kubernetes counts pods, not drives, and cannot see
  them. Drives of a pod that is not Ready are not counted: Kubernetes already
  counts that pod as unavailable.
- **Budget** per pool: `maxUnavailable` = the smaller of that number and the
  wanted value, at most `servers − 1`. Wanted is **1 by default** (one server
  per pool at a time), or the Tenant annotation
  `v1.min.io/pdb-max-unavailable: "<n>"`, capped by the layout. **When drives
  are already unavailable the budget shrinks, down to 0**: no eviction from the
  pool until they are back. `unhealthyPodEvictionPolicy: AlwaysAllow`: a pod
  that is not Ready may always be evicted.
- **Name and selector as upstream v6** (`<tenant>-<pool>`, labels
  `v1.min.io/tenant`, `v1.min.io/pool`), owner the Tenant: the budgets v6 left
  behind are taken over; their `minAvailable` is replaced by `maxUnavailable`.
- **A budget the tenant does not own** whose selector matches one of a pool's
  pods (any name): the Operator keeps no budget of its own for that pool, and
  deletes one it had. Two budgets over one pod make every eviction of it fail.
- A pool whose layout cannot lose one server even with all drives fine (e.g.
  one server with all drives of a set) gets **no** budget and a warning: a
  budget of 0 for good would block every drain of those nodes.
- The budget of a pool no longer in the spec is deleted. Nothing changes while
  the reported layout is not the spec's: a different number of pools, a pool
  whose servers are not the pods of its StatefulSet, or a different number of
  servers (a pool being added, decommissioned or replaced).
- `v1.min.io/pdb: disabled` deletes the tenant's budgets **before** the health
  check calls the tenant, so it works on a tenant that does not answer - the way
  out of a drain a budget blocks.
- Warnings (no budget, a foreign budget, capped, shrunk, a mismatch, a bad
  annotation) are logged when they change, not on every health check (every
  second while the tenant is not green).
- RBAC: the Operator's ClusterRole kept the `policy/poddisruptionbudgets`
  rights after #2338; it lists pods already.

## Why not the obvious alternatives

- **Upstream's formula back.** It counts servers, not drives in a set, and is
  wrong for every pool with more than one drive per server (above).
- **A budget from the layout alone, blind to the drive state.** It promises
  what it does not keep exactly when it matters: 4 servers × 8 drives in sets
  of 16, EC:4 allow one server (4 drives); with one drive already failed on a
  running server, a drain of another server leaves 5 drives of a set missing.
  The readiness of a pod says nothing about its drives: the sidecar's `/ready`
  passes on any HTTP answer of MinIO ([note 21](21-sidecar-readiness-no-delay.md)).
  A budget of 0 while drives are missing is what keeps the data readable; the
  cost is a drain that waits, with the annotation as the way out. (Rook does the
  same for Ceph: its budgets block evictions while the cluster is degraded.)
- **`minAvailable`.** It has to be recomputed when a pool grows; one
  `maxUnavailable` per pool says the same thing and stays right.
- **Compute in the reconcile loop.** The reconcile loop does not know the
  erasure layout; the parity is a server setting and the set size the server's
  choice. The health check already has both from `StorageInfo`.
- **A field in the Tenant CRD.** An annotation leaves the CRD as it is and
  needs no CRD upgrade.
- **The budget in each installation's Helm values.** Static: it does not follow
  a new pool or a failed drive, every installation would have to get the
  arithmetic right, and next to the Operator's it would be a second budget over
  the same pods.

## Effect on running tenants

No pod is restarted: only PodDisruptionBudget objects are created or updated,
at the first health check after the upgrade. A v6 budget changes from
`minAvailable: <half + 1>` to `maxUnavailable: 1`; a drain then evicts one
server of a pool at a time and waits for it to come back (`kubectl drain`
retries). Deleting pods (`kubectl delete pod`, the Operator's own restarts,
`fork/upgrade.md` 2.4) is not an eviction and is not limited.

## Limits

- A failed drive on a green tenant is seen at the next health check, up to 5
  minutes later; an eviction in that time is sized without it.
- A pod that comes back after an eviction counts as healthy when MinIO
  listens, before its drives are back in their sets; if they are still offline
  at the next health check (every second while the tenant is not green), the
  budget shrinks. Objects written while a server was away are healed by MinIO
  in the background; with the availability-optimized storage class (the
  default) they were written with a higher parity.
- Objects of the reduced-redundancy storage class, or written before a higher
  standard parity was set, have less parity than the budget assumes and are
  not protected by it. The annotation cannot go below 1 server.

## Tests

- `TestServersPoolCanLose`: layouts 7 × 1 (EC:3 → 3), 6 × 1 (EC:3, data =
  parity → 2), 5 × 2 (EC:4 → 2), 7 × 2 (EC:4 → 2), 4 × 8 in sets of 16 (→ 1),
  16 × 4 (→ 4), single server and EC:1 (→ 0); with unavailable drives (7 × 2
  with 2 offline → 1, with 3 → 0; 4 × 8 with 1 → 0).
- `TestPoolParity`, `TestEndpointServer`, `TestLayoutMismatch` (pool count,
  server count, a pool replaced by another).
- `TestPoolLayouts`: drives laid out and the backend reported as the server
  does (one parity, `DrivesPerSet`); a pool of sets of 6 after one of sets of
  16 gets EC:3, not pool 0's EC:4; offline and healing drives counted on Ready
  pods only; a drive in an unknown pool and a pool without drives are errors.
- `TestWantedPDBMaxUnavailable`: default, `disabled`, a number, invalid values.
- `TestSyncPoolDisruptionBudgets` (controller-runtime fake client): a v6 budget
  taken over and the missing one created; the annotation capped by the layout;
  a foreign budget of the same name untouched; a foreign budget of another name
  over the pods: no budget of the tenant's; the budget of a removed pool
  deleted; spec and layout disagreeing change nothing; `disabled` deletes only
  the tenant's budgets; a pool that cannot lose a server gets none;
  `AlwaysAllow`; a second sync writes nothing; drives offline on Ready pods
  shrink the budget to 1, then 0, and it grows back; drives of a pod that is not
  Ready are not counted twice; two pools of different set sizes with one
  reported parity.
- Kind (`testing/deploy-tenant.sh`, `check_pool_disruption_budgets`): the
  tenant's budget `myminio-pool-0` is `maxUnavailable: 1`,
  `unhealthyPodEvictionPolicy: AlwaysAllow`, owned by the Tenant; patched back
  to a v6 budget (`minAvailable: 3`), it is taken over again on a real API
  server.
- `gofmt`, `go build ./...`, `go vet ./pkg/...`, `go test ./pkg/...` (Go
  1.27.4, build server).
