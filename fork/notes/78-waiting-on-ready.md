# 78 — `status.waitingOnReady` no longer turns off certificate checks

Date: 2026-12-24. Review 19, finding F5.

The in-process restart of an Operator up to `v7.1.1-aursu.17` (StatefulSet
restart mode) set `status.waitingOnReady`, and `waitForPools` waited on it:
for five minutes, or until `Tenant.MinIOHealthCheck` reported MinIO healthy.
#94 (note 73) removed every writer of the field but left the reader. A value
left by such an Operator, or written by anyone who may update
`tenants/status`, still made the sync call `MinIOHealthCheck`, and that
function set `InsecureSkipVerify = true` on the transport it was given: the
Operator's one shared transport (`Controller.getTransport`). From then until
the process restarted, the Operator did not verify the certificate of any
Tenant, including on the admin client that carries the root credentials.

## What changed

- `waitForPools` clears a `waitingOnReady` it finds and goes on; it no longer
  waits on it.
- `Tenant.MinIOHealthCheck` is removed: it had no other caller, and its side
  effect on the transport was the defect. `ErrMinIORestarting`, returned only
  by that wait, is removed too.
- The field stays in the API (`TenantStatus.WaitingOnReady`): Tenants written
  by older Operators carry it. Its comment says it is set only by them; the
  CRD reference is regenerated (`make regen-crd-docs`, that line only).

## Tests

`TestWaitForPools_WaitingOnReadyLeftByAnOlderOperator`: a fresh
`waitingOnReady` on a running Tenant, the transport built with a TLS config
as `createTransport` does. On `master` the sync stops with "MinIO is
restarting"; with the change the field is cleared in the same sync, the sync
goes on and `InsecureSkipVerify` stays false. `go test ./pkg/...` passes;
golangci-lint: 0 issues.

## Why not keep the wait without the side effect

Nothing sets the field any more, so the wait would serve only a value left by
an older Operator. Such a value dates from before the Operator was replaced,
and the Operator's own restart paths check the Tenant's health before they
touch a pod.
