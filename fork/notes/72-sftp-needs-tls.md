# 72 — SFTP needs TLS: the Operator refuses the combination

Date: 2026-12-22. Decision O3 by Alexander (2026-12-22): refuse it in the
Tenant validation.

## Problem

`features.enableSFTP: true` was accepted on a tenant without TLS
(`requestAutoCert: false` and no `externalCertSecret`). The Operator starts
MinIO with `--sftp ssh-private-key=/tmp/certs/private.key`
(`pkg/resources/statefulsets/minio-statefulset.go`). That file is the TLS
private key: AutoCert or the first external certificate puts it at the root of
`/tmp/certs`. Without either, the file is missing, and MinIO exits at start
(minio `cmd/sftp-server.go`). The pods crash-loop, and nothing on the Tenant
says why.

## What

- `Tenant.Validate` (`pkg/apis/minio.min.io/v2/helper.go`) calls
  `validateSFTP`. With SFTP on and `TLS()` false, it returns
  `features.enableSFTP needs TLS: the SFTP server uses the TLS private key as
  its host key; set requestAutoCert or externalCertSecret`.
- As with any validation error, the Operator writes the text into the Tenant's
  `status.currentState` (`main-controller.go`) and goes no further: no
  StatefulSet is created or changed.
- `types.go`: the `enableSFTP` comment says it needs TLS, and
  `docs/tenant_crd.adoc` is regenerated from it (`make regen-crd-docs`).
- `helm/tenant/values.yaml`: the same, as a comment at `enableSFTP`.

A tenant that already runs with this combination is not running: its MinIO
exits at start. Refusing it breaks nothing that worked. The fix for such a
tenant is to turn on TLS or turn off SFTP.

## Why not the obvious alternatives

- **Leave SFTP off and emit an event** (the other option of O3). The tenant
  would run without a feature it asks for, and the event is easy to miss.
- **Generate an SSH host key for SFTP.** MinIO can take any key, but that is
  a new Secret to create, rotate and document for a combination no one can use
  today.

## Tests

On the build host in `golang:1.27.5`:

- `TestTenant_ValidateSFTP` checks six cases: SFTP unset or off without TLS;
  SFTP on with AutoCert (explicit and default), and with an external
  certificate; SFTP on without TLS is refused. Each case goes through both
  `validateSFTP` and `Validate`.
- `go vet ./pkg/apis/...` and `go test ./pkg/apis/... ./pkg/resources/...
  ./pkg/controller/...` pass.
- `make regen-crd-docs` changes only the `enableSFTP` text.

## Not changed here

The SFTP page of the aursu/minio documentation (`file-transfer-protocol-k8s`)
gets the TLS requirement with the Operator release that carries this change.
