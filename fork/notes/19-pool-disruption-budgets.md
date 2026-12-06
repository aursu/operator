# 19 - Pod disruption budgets for the tenant's pools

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

- **Layout from the tenant itself.** Per pool: data and parity drives of the
  standard storage class (`Backend.StandardSCData`, `StandardSCParities`, or
  the single `StandardSCParity` of older servers), and the largest number of
  drives one server holds in one erasure set, counted from `Disks`
  (`PoolIndex`, `SetIndex`, host of `Endpoint`). No assumption about how the
  server lays out sets (it puts the hosts innermost: `host1/data1`,
  `host2/data1`, ...; the count works for any layout).
- **Servers a pool can lose** = `parity / drives per server in a set`
  (integer division); one drive less when data equals parity, where a write
  needs `data + 1` drives.
- **Budget** per pool: `maxUnavailable` = the smaller of that number and the
  wanted value, at most `servers - 1`. The wanted value is **1 by default**
  (one server per pool at a time), or the Tenant annotation
  `v1.min.io/pdb-max-unavailable: "<n>"`; a larger wish is capped by the
  layout. `v1.min.io/pdb: disabled` turns the budgets off and deletes the
  ones the tenant owns.
- **Name and selector as upstream v6** (`<tenant>-<pool>`, labels
  `v1.min.io/tenant`, `v1.min.io/pool`), owner the Tenant: the budgets v6 left
  behind are taken over; their `minAvailable` is replaced by `maxUnavailable`.
- A budget of that name the tenant does not own is left as it is (logged).
- A pool whose erasure set cannot lose one server (e.g. one server with all
  drives of a set) gets **no** budget and a warning: a budget of 0 would block
  every drain of those nodes for good.
- The budget of a pool no longer in the spec is deleted. While the spec and
  the reported layout have a different number of pools (a pool being added or
  decommissioned) nothing is changed.
- RBAC: the Operator's ClusterRole kept the `policy/poddisruptionbudgets`
  rights after #2338; nothing to add.

## Why not the obvious alternatives

- **Upstream's formula back.** It counts servers, not drives in a set, and is
  wrong for every pool with more than one drive per server (above).
- **`minAvailable`.** It has to be recomputed when a pool grows; one
  `maxUnavailable` per pool says the same thing and stays right.
- **Compute in the reconcile loop.** The reconcile loop does not know the
  erasure layout; the parity is a server setting (`MINIO_STORAGE_CLASS_STANDARD`
  or the default by set size), and the set size is the server's choice. The
  health check already has it from `StorageInfo`.
- **A field in the Tenant CRD.** An annotation leaves the CRD as it is
  and needs no CRD upgrade.
- **The budget in each installation's Helm values.** Static: it does not follow
  a new pool, and every installation would have to get the arithmetic right.

## Effect on running tenants

No pod is restarted: only PodDisruptionBudget objects are created or updated,
within one health-check interval after the upgrade. A v6 budget changes from
`minAvailable: <half + 1>` to `maxUnavailable: 1`; a drain then evicts one
server of a pool at a time and waits for it to come back (`kubectl drain`
retries). Deleting pods (`kubectl delete pod`, the Operator's own restarts,
`fork/upgrade.md` 2.4) is not an eviction and is not limited.

## Open for review

- The warning for a pool without a budget is logged on every health check.
- Objects written with the reduced-redundancy storage class have a lower
  parity and are not counted; a tenant that uses it should set
  `v1.min.io/pdb-max-unavailable` itself.
- No Kind test yet: a check that a tenant of the test gets `<tenant>-pool-0`
  with `maxUnavailable: 1` would fit the existing tenant tests.

## Tests

- `TestServersPoolCanLose`: twelve layouts, among them 7 × 1 (EC:3 → 3),
  6 × 1 (EC:3, data = parity → 2), 5 × 2 (EC:4 → 2), 7 × 2 (EC:4 → 2),
  4 × 8 in sets of 16 (→ 1), 16 × 4 (→ 4), single server and EC:1 (→ 0).
- `TestPoolLayouts`: drives laid out as the server does; the single-parity
  fallback; a drive in an unknown pool and a pool without drives are errors.
- `TestWantedPDBMaxUnavailable`: default, `disabled`, a number, invalid values.
- `TestSyncPoolDisruptionBudgets` (controller-runtime fake client): a v6 budget
  taken over and the missing one created; the annotation capped by the layout;
  a foreign budget untouched; the budget of a removed pool deleted; spec and
  layout disagreeing change nothing; `disabled` deletes only the tenant's
  budgets; a pool that cannot lose a server gets none.
- `gofmt`, `go build ./...`, `go vet ./pkg/controller/`, `go test
  ./pkg/controller/ ./pkg/runtime/`, `go mod tidy -diff` clean (Go 1.27.4,
  build server).
