# 86 - `--hosts-template` removed

Date: 2026-12-24. Backlog row O1b; Alexander chose removal over a fix.

## Problem

`--hosts-template` was registered as a Go `flag` in
`pkg/controller/controller.go`, but `minio/cli` parses the arguments first:
`minio-operator --hosts-template x controller` and
`minio-operator controller --hosts-template x` both exit 1 with
`flag provided but not defined: -hosts-template` (`.17` image, note 71). No
release of this fork, and no upstream release with the same command layout,
could run with it. Its code was also wrong where it ran: the template numbered
hosts across pools (`{4...7}` for a second pool) while each pool's pods count
from 0, and its value never reached the servers' arguments (every caller of
`GetContainerArgs` passed `""`); it changed only the certificate's DNS names
and the PDB's layout check.

## Change

- The flag, the controller's `hostsTemplate` field and `NewController`'s
  parameter are removed.
- `Tenant.TemplatedMinIOHosts` and `hostsTemplateValues` are removed;
  `MinIOEndpoints` and `GetContainerArgs` lose their template parameter, and
  `NewPoolArgs` its `HostsTemplate` field, which nothing read.
- `generateMinIOCryptoData` always uses `AllMinIOHosts`.
- `layoutMismatch` (the PDB layout check, note 19) always compares the servers
  with the pods of each pool's StatefulSet: the `byName` switch existed only
  for a template.
- `docs/custom-name-templates.md` and its line in `README.md` are removed.
- Tests: `TestTemplateVariables` is removed with the function; the template
  case of `TestLayoutMismatch` is removed; `TestGetContainerArgs` loses the
  parameter.

Nothing changes for a running Operator: the value was always `""`. The
sidecar module (`sidecar/`, its own `go.mod`) calls `GetContainerArgs` and is
built and tested with the change.

## Why not the obvious alternative

Wiring the flag into the `controller` command and numbering hosts per pool
would add a feature no one could have used, and with it a name scheme the
servers' arguments, the certificates and the PDB check would all have to
agree on. Custom host names for trusted certificates are possible without it:
`spec.certConfig.dnsNames` adds names to the certificate the Operator asks
for, and `externalCertSecret` takes a certificate issued elsewhere.

## Checked

On the build host: `go build ./...`, `go vet ./...`, `go test ./...` for the
root module and for `sidecar/`; golangci-lint v2.15.0: 0 issues in both.
