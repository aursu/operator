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
  `MINIO_UPDATE=on` stays. A value set by the user (`spec.env`, or the
  tenant's configuration Secret) is kept as before; a configuration Secret
  that was once filled with a copy of a generated `config.env` still
  carries upstream's key and needs that line removed by hand.
- `DefaultMinIOUpdateURL` is removed; `UpdateURL` returns an error when no
  URL is given instead of falling back to it.
- Note 11 corrected: it listed the URL as an open problem.

## Effect on running tenants

The variable leaves `config.env`. A server compares its `MINIO_*`
variables with its peers at start-up and goes on only when at least half
of the other servers, `(N-1)/2` of N, have the same (all pools count). The
upgrade to the release carrying this change rolls the pods anyway (new
sidecar); this time the restarted servers wait until that many have the new
configuration, as on any upgrade that changes it. With 4 servers that is
the second one (measured: 10–30 s in which writes fail); with more servers
the wait, and the time without write quorum, grows with N. Data and
configuration are otherwise unchanged. A readiness probe on
`/minio/health/cluster` in a Tenant stops this roll at the first pod
(`fork/install.md`).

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
- `TestUpdateURL`: the sha256sum URL under the Operator's endpoint; no URL
  is an error.
- `gofmt`, `go build ./...`, `go vet`, `go test ./pkg/configuration/...
  ./pkg/apis/... ./pkg/controller/...` pass (Go 1.27.4, build server).
