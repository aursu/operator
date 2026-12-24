# 77 — One Tenant can no longer stop the Operator

Date: 2026-12-24. Review 19 (Fable, files changed by #93 and #94) found two
Tenants that make the Operator panic. `runWorker` runs under
`runtime.HandleCrash`, which logs and panics again (`ReallyCrash = true` in
apimachinery v0.35.3), so the process ends. The Tenant is still queued after
the restart: the Operator goes into `CrashLoopBackOff` and serves no Tenant of
the cluster until that Tenant is deleted. Anyone who may create a Tenant in a
namespace the Operator watches could do it. Both are upstream code.

## What changed

- **`spec.pools: []`.** `Validate` refused only a missing list
  (`t.Spec.Pools == nil`); an empty one passed, and the certificate step of
  the same sync indexed the first pool (`MinIOHeadlessServiceHost`, `index out
  of range [0] with length 0`). `Validate` now refuses `len(t.Spec.Pools) == 0`
  with the same message, and `MinIOHeadlessServiceHost` does not index a
  missing pool.
- **KES with an external client certificate.** In `NewPool` the condition
  that picks the keys of `spec.externalClientCertSecret` compared, as its third
  type, the type of `spec.kes.externalCertSecret`: a nil pointer when KES has
  an AutoCert server certificate. With a client certificate of type `""`
  (Opaque) or `cert-manager.io/v1`, the Operator panicked; with
  `cert-manager.io/v1` and an external KES certificate of another type, the pod
  template asked for `public.crt`/`private.key`, which a cert-manager Secret
  does not have. The condition now compares the client certificate's type.
- **A panic in one sync no longer ends the process.** `processNextItem` runs
  the sync through `syncRecovered`: a panic is logged with its stack and
  returned as an error, so the key goes back to the queue with the usual
  back-off and the worker goes on with the next key. It covers both queues
  (Tenants and health checks).
- **`sftp_validate_test.go`** built its Tenant with `Pools: []Pool{}`, so its
  cases without an error passed only through the gap above. It now has a pool
  that `Validate` accepts and checks that a refusal is the SFTP one.

## Tests

`TestTenant_ValidateNoPools`, `TestTenant_AllMinIOHostsNoPools`,
`TestNewPool_KESClientCertKeys` (four types, with and without an external KES
certificate) and `TestProcessNextItem_SyncPanic`. On `master` (`b5310c5c`) the
first two fail, the third and fourth panic; with the change all pass, as does
`go test ./pkg/...`. golangci-lint: 0 issues.

## Why not `minItems: 1` in the CRD

It would refuse `pools: []` already at the API server, but it changes the CRD
that users install, and the CRD manifests wait for their regeneration (backlog
"CRD manifests behind `k8s.io/api`"). `Validate` is enough to keep the sync
from reaching the pools; the comment in `types.go` already says a Tenant needs
one pool.

## Why recover instead of letting the process crash

Crashing is the client-go default so that a bug is noticed. Here the bug is
triggered by one object and the cost of the crash falls on every Tenant of the
cluster, again after each restart. With the recover the panic is still in the
log with its stack, and the Tenant that caused it is retried with a back-off.
