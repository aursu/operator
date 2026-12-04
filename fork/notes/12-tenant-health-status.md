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
  gates a rolling restart; not this fix.

## Tests

- `TestTenantHealthStatus` (`pkg/controller/monitoring_test.go`), 10
  cases through the same steps as `updateHealthStatusForTenant`; among
  them the two defects: a 503 with all drives online stays red, and a
  failed check on a green tenant gives red (`Health check failed`).
  Others: drives offline or healing → yellow with the message, online
  below the write quorum → red, a pod not running stays yellow over
  healthy drives, `StorageInfo` failed keeps the cluster check's green.
- `gofmt -l` clean, `go build ./...`, `go vet ./pkg/controller/`,
  `go test ./pkg/controller/... ./pkg/apis/...` pass (Go 1.27.4, build
  server).
- Not tested on a cluster with the fixed Operator yet; the next bench
  run with a development build will show the status during a rolling
  restart.
