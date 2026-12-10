# 44 - fewer API calls per sync: the Secret cache, no unused reads, no dry run for nothing

Date: 2026-12-09. First part of the API savings the external reviews listed
(review 02 section 3, review 01 section 4, review 03 3.1). It goes into `.9`
(Alexander, 2026-12-09: "all goes into `.9`"). Each sync of each tenant did these
calls even when nothing changed.

## What

- **The rendered Secret is not created again in every sync.** `syncConfiguration`
  sent a `Create` for the rendered Secret each time and ignored `AlreadyExists`. The
  Secret is named after its content and never changes. Now the Secret metadata
  cache, the tenant Secret informer the Operator already runs (note 27), is asked
  first: a Secret it has is not created.
- **The garbage collection reads the cache.** `gcRenderedConfigurations` listed
  the tenant's rendered Secrets from the API in every sync. It now takes them from
  the same cache (`renderedSecrets`, by namespace index, with the tenant and
  rendered-configuration labels). A Secret the cache does not have yet is collected
  by a later sync.
- **`getSystemCfgFromStatefulSet` only where it is used.** It reads the expected
  and the live StatefulSet's configuration twice per pool per sync, and only the
  RollingUpdate path uses the result. With Operator-driven restarts it was thrown
  away. It now runs only on the opt-out path.
- **No dry-run pod for a target that restarts nothing.** When a new target only
  needs recording (class None), `validateRestart` no longer dry-runs a pod of each
  pool: no pod is created from that template.

Without the cache (tests that do not set it) every path asks the API as before.

## Why not the obvious alternatives

- **A full Secret informer for the tenants' namespaces.** It would hold every
  Secret's data in memory. The metadata informer is already there and enough to
  know whether a Secret exists and which ones carry the labels.
- **Skip the dry run for pools without outdated pods** (review 03, 3.1). That would
  drop the quota refusal of a pool short of replicas (note 38).

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok.
- `TestGCRenderedConfigurations` gains a case "from the Secret cache" with no
  `list secrets` call; `TestRenderedSecretNotCreatedWhenCached`.
- Mutation check (`tools/mutation-checks/mutate-l5a.sh` in the knowledge base):
  - "GC lists from the API" and "rendered Secret created in every sync" are caught.
  - "another tenant's Secrets collected" survives, by design. The label filter
    duplicates the owner check that follows it (`IsControlledBy`), so no other
    tenant's Secret is deleted either way.
