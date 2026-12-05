# 12 - Tenant health status: never green over a failed check

## Problem

`updateHealthStatusForTenant` (`pkg/controller/monitoring.go`) sets
`status.healthStatus` in steps:

1. the cluster health check (`madmin.Healthy`, `/minio/health/cluster`
   through the tenant Service): healthy → green, otherwise red;
2. a pod not `Running` → yellow;
3. the drive counts from `StorageInfo`: drives offline or healing →
   yellow; fewer drives online than the write quorum → red; and then
   **"no drive offline and none healing → green"**.

Two defects:

- **Step 3 raises the status.** Its last rule makes the tenant green
  whenever `StorageInfo` lists every drive as `ok`, whatever steps 1 and
  2 found. So does its first rule: drives offline turn a red tenant
  yellow. A tenant whose servers answer 503 on `/minio/health/cluster`
  (no write quorum) shows green as long as the server that answers
  `StorageInfo` lists all drives.
- **A failed check keeps the old status.** If `madmin.Healthy` returns
  an error (timeout, connection refused), the function logs and returns
  without writing anything: a tenant that was green stays green while
  the Operator cannot reach it.

Measured on a kind bench (4 servers × 2 drives, rolling restart of the
pods): every server answered 503 on `/minio/health/cluster` for 10–30 s
and writes failed with a write quorum error, while the tenant showed
`Initialized / green` throughout.

## Change

- `applyClusterHealth` sets the baseline from the cluster check, as
  step 1 did; a failed check is now **red** with the new message
  `Health check failed`, written to the status, and the function stops
  there (the later steps need the check's write quorum).
- `degradeHealth` is the only way the later steps change the status: it
  makes it worse, never better (green < yellow < red). A status at the
  same level gets the step's message if it has none.
- Step 2 uses `degradeHealth`.
- Step 3 becomes `applyDriveHealth`: offline or healing → yellow with its
  message, online below the write quorum → red, both through
  `degradeHealth`. The "→ green" rule is gone: green comes only from a
  healthy cluster check.

After a review of the first version (all points traced in the code):

- **No better status before the drives are checked.** The status is
  written once before `StorageInfo` ("partial status update", which can
  take up to 120 s) and once after. The first write used to carry the
  cluster check's green, so a tenant with an offline drive showed green
  while `StorageInfo` ran and yellow after it, on every check (already so
  upstream). Now the first write shows the computed status only if it is
  not better than the one the tenant carries; a worse one shows at once.
  If `StorageInfo` fails, the status is not raised above the stored one
  either: green needs a healthy cluster check **and** the drives.
- **A conflict no longer drops the status.** `updatePoolStatus` answers a
  conflict by reading the latest tenant and writing *its* status back, so
  a health status computed while the main reconcile wrote the tenant was
  lost; a red could vanish. The health check now writes through
  `updateHealthStatus`: on a conflict it puts the health fields (status,
  message, drive counts, write quorum, usage) onto the latest version and
  writes once more, keeping that version's other fields. Other callers of
  `updatePoolStatus` are unchanged.
- **Healing drives are counted.** The server reports `HealingDrives` in
  the cluster check only for maintenance calls, which the Operator does
  not make, so the yellow "Healing" status could not happen. A healing
  drive shows in `StorageInfo` as state `ok` with its healing flag;
  `countDrives` counts it as online and as healing.
- `updatePoolStatusWithRetry` called `EnsureDefaults` on the result before
  checking the error; a failed update may return no object.

Behaviour that follows, on purpose:

- A new tenant shows red `Health check failed` from its first check until
  MinIO answers (pods pending, servers starting): it does not serve yet.
  Upstream left the status empty until the servers answered, then red
  `Service Unavailable` until they had quorum.
- A tenant that is not green does not get past `currentState` `Waiting for
  Tenant to be healthy` in the main reconcile (`main-controller.go`; event
  `WaitingMinIOIsHealthy`, "Waiting for MinIO to be ready"; users and buckets
  not provisioned meanwhile).
  That was so upstream too; it now also applies to a tenant the Operator
  cannot reach, which upstream kept green.
- The health checks run in one worker, each up to 60 s. A tenant that
  cannot be reached is checked every second, as any non-green tenant was
  already; it delays other tenants' checks.

Unchanged: the checks themselves, how often they run (every
`MONITORING_INTERVAL` minutes, 1 s after a tenant pod changes, every 1 s
while not green), and that the check asks one server through the
Service.

## Why not the obvious alternatives

- **Yellow, not red, for a failed check.** Yellow means "serving, with
  less resilience". A check that cannot reach the Service says nothing of
  the kind; clients through the same Service fail too. Red is retried
  every second and clears on the first healthy check.
- **Keep the old status but add a message.** Anything reading only
  `healthStatus` (dashboards, `kubectl get tenant`) would still see
  green.
- **Ask every server instead of one through the Service.** A better
  signal during a rolling restart (servers disagree for seconds), but a
  larger change, which belongs with the question of how the Operator
  gates a rolling restart; not this fix. (2026-12-05: the Operator keeps
  upstream's rolling restart and does not gate it; why a change of image or
  configuration restarts this way: [install.md](../install.md), "Servers
  that restart".)

## Tests

- `TestTenantHealthStatus` (`pkg/controller/monitoring_test.go`), 17
  cases through the same steps as `updateHealthStatusForTenant` (the
  test replays the steps; it does not run the function, which needs
  clients); among them the two defects: a 503 with all drives online
  stays red, and a failed check on a green tenant gives red (`Health
  check failed`). Others: drives offline or healing → yellow with the
  message (healing named when both), online below the write quorum →
  red, a pod not running stays yellow over healthy drives, a stored
  yellow or red is not raised when `StorageInfo` fails, a stored red goes
  green with a healthy check and healthy drives.
- `TestCountDrives`: a healing drive (`ok` + healing flag) counts as
  online and healing.
- `TestUpdateHealthStatusConflict` (fake clientset, one conflict on the
  status update): the health fields are written, the latest version's
  `currentState` is kept.
- `gofmt -l` clean, `go build ./...`, `go vet ./pkg/controller/`,
  `go test ./pkg/controller/... ./pkg/apis/...` pass (Go 1.27.4, build
  server).
- Not tested on a cluster with the fixed Operator yet; the next bench
  run with a development build will show the status during a rolling
  restart. (2026-12-05: that bench run is in note 13, "Tests".)
