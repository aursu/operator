# 19 - Pod disruption budgets for the tenant's pools

Date: 2026-12-06, revised 2026-12-07 after two reviews (drive state, a second
budget over the same pods, unhealthy pods, the `disabled` annotation on a
tenant that does not answer) and made opt-in (off by default).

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

**Off by default.** On for every tenant with the Operator's environment
`OPERATOR_POOL_DISRUPTION_BUDGETS=on`; per tenant the annotation
`v1.min.io/pdb: enabled` turns them on and `v1.min.io/pdb: disabled` turns them
off (the Operator then deletes the budgets it owns for the tenant). Off -
neither variable nor annotation - the Operator creates, changes and deletes no
budget, the upstream v6 leftovers included: the behaviour of `v7.1.1-aursu.6`.
A value of the annotation other than these two is logged and ignored; the
variable is on for `on`, `true`, `yes`, `1`, `enabled`. To stop the budgets of a
tenant, `disabled`: removing the variable or the annotation leaves them as last
written (a budget of 0 stays 0), since off touches nothing. `disabled` deletes
every budget the tenant owns, v6 leftovers included.

When on, `pkg/controller/pdb.go`, called by the health check
(`updateHealthStatusForTenant`) right after a successful `StorageInfo`:

- **Layout from the tenant itself.** Per pool: the set size
  (`Backend.DrivesPerSet`), the parity of the standard storage class, and the
  largest number of drives one server holds in one erasure set, counted from
  `Disks` (`PoolIndex`, `SetIndex`, the server = the first label of the
  endpoint's host, i.e. the pod name). No assumption about how the server lays
  out sets.
- **Parity per pool.** The server applies one parity to all pools - the
  configured one, or the default for pool 0's set size - and refuses to start
  when it is more than half of a pool's set (`cmd/erasure-server-pool.go`,
  `ValidateParity`). It reports that parity once (`StandardSCParity`;
  `StandardSCParities` is never sent) and `StandardSCData[i]` = set size − that
  parity. Per pool: the set size from `DrivesPerSet`, data = set size − parity;
  the parity is capped at half the set only as a guard against a report that
  breaks the server's rule.
- **Servers a pool can lose** = (parity − unavailable drives) / drives per
  server in a set (integer division); one drive less when data equals parity,
  where a write needs `data + 1` drives. **Unavailable drives** = the largest
  number, over the pool's sets, of drives that are not `ok` or are healing,
  whatever the state of their server's pod. Kubernetes counts pods, not drives.
  A server that is down is counted twice - by Kubernetes as a pod that is not
  Ready, here by its drives - which only makes the budget stricter while it is
  down (one server at a time stays one server at a time; a wanted value above
  1 is honoured up to about half of what the layout allows). Counting its drives
  is what keeps the budget down when its pod is Ready again but its drives are
  not back yet: a Ready pod means the MinIO process listens
  ([note 21](21-sidecar-readiness-no-delay.md)), and Kubernetes would allow the
  next eviction at once.
- **Budget** per pool: `maxUnavailable` = the smaller of that number and the
  wanted value, at most `servers − 1`. Wanted is **1 by default** (one server
  per pool at a time), or the Tenant annotation
  `v1.min.io/pdb-max-unavailable: "<n>"`, capped by the layout. **When drives
  are already unavailable the budget shrinks, down to 0**: no eviction from the
  pool until they are back. `unhealthyPodEvictionPolicy` is left to Kubernetes'
  default: a pod that is not Ready may be evicted only while the pool is within
  its budget. `AlwaysAllow` would let a drain evict a serving pod in the second
  its readiness probe fails (period 1 s, one failure, a 500 ms check), whatever
  the budget.
- **Name and selector as upstream v6** (`<tenant>-<pool>`, labels
  `v1.min.io/tenant`, `v1.min.io/pool`), owner the Tenant: the budgets v6 left
  behind are taken over; their `minAvailable` is replaced by `maxUnavailable`.
- **A budget the tenant does not own** whose selector matches one of a pool's
  pods (any name; an empty selector matches every pod of the namespace): the
  Operator keeps no budget of its own for that pool, and deletes one it had.
  Two budgets over one pod make every eviction of it fail.
- A pool whose layout cannot lose one server even with all drives fine (e.g.
  one server with all drives of a set) gets **no** budget and a warning: a
  budget of 0 for good would block every drain of those nodes.
- The budget of a pool no longer in the spec is deleted. Nothing changes while
  the reported layout is not the spec's: a different number of pools or of a
  pool's servers, or a pool whose servers are not the pods of its StatefulSet
  (`<statefulset>-<ordinal>`; not checked with a hosts template, whose names
  are not pod names) - a pool being added, decommissioned or replaced.
- `v1.min.io/pdb: disabled` deletes the tenant's budgets **before** the health
  check calls the tenant, so it works on a tenant that does not answer - the way
  out of a drain a budget blocks.
- Warnings (no budget, a foreign budget, capped, shrunk, a mismatch, a bad
  annotation) are logged when they change, not on every health check (every
  second while the tenant is not green). A budget that is already right is not
  written again; one list of the namespace's budgets per health check serves
  the foreign check, the update and the deletions, and the pods come from the
  health check's own list.
- RBAC: the Operator's ClusterRole kept the `policy/poddisruptionbudgets`
  rights after #2338; it lists pods already.

## Why off by default

A budget changes how the whole cluster is maintained: a drain waits, and while
drives are missing it waits until they are back. Upstream removed the budgets
in v7.0.0, so a cluster coming from upstream v7 has none, and one from v6 has
the old ones, unmanaged. Turning them on silently with an Operator upgrade would
change node maintenance for every user of this fork; it is a decision per
cluster (the variable) or per tenant (the annotation). It also keeps a mistake
in this logic away from the tenants that did not ask for it.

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

None while the budgets are off (the default). When they are turned on, no pod
is restarted: only PodDisruptionBudget objects are created or updated, at the
first health check after that. A v6 budget changes from
`minAvailable: <half + 1>` to `maxUnavailable: 1`; a drain then evicts one
server of a pool at a time and waits for it to come back (`kubectl drain`
retries). Deleting pods (`kubectl delete pod`, the Operator's own restarts,
`fork/upgrade.md` 2.4) is not an eviction and is not limited.

## Limits

- A failed drive on a green tenant is seen at the next health check, up to 5
  minutes later; an eviction in that time is sized without it.
- **A budget of 0 also blocks the drain of the node that holds the failed
  drive**, although evicting that server would be safe (its drives include the
  failed one). With local volumes the drive comes back only after that node is
  serviced. The way out: `v1.min.io/pdb: disabled` for the time of the work;
  deleting that pod by hand once its node is cordoned (otherwise it comes back
  with the same failed drive); or `kubectl drain --disable-eviction`, which
  ignores every budget of every pod on that node.
- A pod that is not Ready blocks its own eviction while the pool is out of
  budget (Kubernetes' default policy, above); the same ways out apply.
- Objects written while a server was away are healed by MinIO in the
  background; with the availability-optimized storage class (the default) they
  were written with a higher parity.
- Objects of the reduced-redundancy storage class, or written before a higher
  standard parity was set, have less parity than the budget assumes and are
  not protected by it. The annotation cannot go below 1 server.

## Tests

- `TestServersPoolCanLose`: layouts 7 × 1 (EC:3 → 3), 6 × 1 (EC:3, data =
  parity → 2), 5 × 2 (EC:4 → 2), 7 × 2 (EC:4 → 2), 4 × 8 in sets of 16 (→ 1),
  16 × 4 (→ 4), single server and EC:1 (→ 0); with unavailable drives (7 × 2
  with 2 offline → 1, with 3 → 0; 4 × 8 with 1 → 0).
- `TestPoolParity`, `TestEndpointServer`, `TestIsPodOf`, `TestLayoutMismatch`
  (pool count, server count, a pool replaced by another, a pool name that is a
  prefix of another's, a hosts template).
- `TestPoolLayouts`: drives laid out and the backend reported as the server
  does (one parity, `DrivesPerSet`); a pool of sets of 8 after one of sets of
  16 (EC:4, data = parity there); offline and healing drives, the most of one
  set; a drive in an unknown pool and a pool without drives are errors.
- `TestWantedPDBMaxUnavailable`: default, a number, invalid values.
- `TestPDBModeOf`: the variable on or off, the annotation `enabled`,
  `disabled` or another value, in every combination.
- `TestPoolDisruptionBudgetsOffByDefault`: off, a v6 budget is neither changed
  nor deleted and no budget is created; the annotation `enabled` turns them on
  for one tenant.
- `TestSyncPoolDisruptionBudgets` (controller-runtime fake client): a v6 budget
  taken over and the missing one created; the annotation capped by the layout;
  a foreign budget of the same name untouched; a foreign budget of another name
  over the pods, and one with an empty selector: no budget of the tenant's; the
  budget of a removed pool deleted; spec and layout disagreeing change nothing;
  `disabled`: the sync leaves the budgets, the health check's delete takes only
  the tenant's; a pool that cannot lose a server gets none; an `AlwaysAllow`
  left behind is removed; a second sync writes nothing; offline drives shrink
  the budget to 1, then 0, and it grows back; a server whose drives are not back
  keeps the budget at 0 whatever its pod; two pools of different set sizes with
  one reported parity.
- Kind (`testing/deploy-tenant.sh`, `check_pool_disruption_budgets`): no budget
  while off (the Operator installed without the variable, the tenant green);
  with the annotation `enabled` the tenant's budget `myminio-pool-0` is
  `maxUnavailable: 1`, owned by the Tenant; a server kept away (its node
  cordoned, its pod Pending) takes the budget to 0 and an eviction is refused
  by it; `disabled` deletes the budget while the tenant is not green;
  patched back to a v6 budget (`minAvailable: 3`), it is taken over again on a
  real API server; an eviction (dry run) is allowed with all pods Ready and
  refused while one is not.
- `gofmt`, `go build ./...`, `go vet ./pkg/...`, `go test ./pkg/...` (Go
  1.27.4, build server).
