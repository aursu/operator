# 46 - the credentials of a rendered Secret are read once

Date: 2026-12-09. Third part of the API savings of the external reviews (review 02
section 3: "the credentials cached for the health check"). In `.9` (Alexander,
2026-12-09).

## What

`getTenantCredentials` reads the root credentials from the rendered configuration
Secret of the tenant's running servers (note 27). It made a `GET` of that Secret
each time it was called:

- the health check calls it every second while a tenant is not green;
- the sync calls it too.

A rendered Secret is immutable and named after the hash of its content, so the
same name always holds the same configuration. Its parsed configuration is now
kept by namespace/name (`credentialsCache`). Only a Secret that carries the
rendered-configuration label is cached. Copies are handed out, so a caller that
changes the map changes no entry. The cache holds at most 512 entries and starts
over when full; a few per tenant are in use at a time.

The fallback to the tenant's own Secrets (no rendered configuration yet) is not
cached: those Secrets can change.

## Why not the obvious alternatives

- **A full Secret informer for the tenants' namespaces.** It would hold every
  Secret's data. The rendered Secrets that matter are a few per tenant, and their
  content is fixed by their name.
- **A ttl.** Nothing can make a cached entry wrong while its name is the same; a
  Secret re-created under the name has the same content.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`
  ok.
- `TestRenderedCredentialsCached`: three calls, one `GET`; a caller changing the
  returned map does not change the next result.
- Mutation check (`tools/mutation-checks/mutate-l5c.sh` in the knowledge base):
  "nothing cached" and "the cached map handed out" are both caught.
