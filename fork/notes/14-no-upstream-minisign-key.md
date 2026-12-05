# 14 - No upstream signing key in the tenant's configuration

## Problem

`buildTenantEnvs` (`pkg/configuration/tenant_configuration.go`) wrote
`MINIO_UPDATE_MINISIGN_PUBKEY=RWTx5Zr1…` into every tenant's `config.env`:
upstream MinIO's release signing key. The variable overrides the key built
into the server. The server fork (aursu/minio) signs its releases with its
own key (minisign key ID `2E3AFDFB5DE980EF`) and has that key as its
default, so with the Operator's value no binary of the fork could pass the
signature check of an update: neither the Operator's in-place update nor
`mc admin update` run by hand.

`DefaultMinIOUpdateURL` (`dl.min.io/...`) was the default of
`Tenant.UpdateURL`. The one caller always passes the Operator's own update
endpoint, so it was never used; `dl.min.io` no longer serves binaries
anyway.

## Change

- `MINIO_UPDATE_MINISIGN_PUBKEY` is no longer set: the server uses its own
  key (the fork's key for the fork's images, upstream's for upstream's).
  `MINIO_UPDATE=on` stays.
- `DefaultMinIOUpdateURL` is removed; `UpdateURL` returns an error when no
  URL is given instead of falling back to it.
- Note 11 corrected: it listed the URL as an open problem.

## Effect on running tenants

The variable leaves `config.env`. A server compares its `MINIO_*`
variables with its peers at start-up and waits for half of them to match
(report on the bench: a rolling restart that changes a variable has a short
window, 10–30 s, in which writes fail until the second server is back).
The upgrade to the release carrying this change rolls the pods anyway (new
sidecar); this time the first restarted server waits for the second, as on
any upgrade that changes the configuration. Data and configuration are
otherwise unchanged.

## Why not the obvious alternatives

- **Set the fork's key instead.** The server already defaults to it, and a
  tenant running upstream's images would then fail its own updates. No
  value is right for both; the server's default is.
- **Keep the URL default and point it at the fork's releases.** Nothing
  calls it; a default that is never used only invites someone to rely on
  it.

## Tests

- `pkg/configuration` tests: the expected `config.env` of three tenants no
  longer carries the variable; the generic two-variable formatting case
  keeps it as input data.
- `gofmt`, `go build ./...`, `go vet`, `go test ./pkg/configuration/...
  ./pkg/apis/... ./pkg/controller/...` pass (Go 1.27.4, build server).
