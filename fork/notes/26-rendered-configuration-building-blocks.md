# 26 - rendered configuration building blocks: sources, render, decision

Date: 2026-12-08. Part 3 of the delivery of [note 22](22-operator-driven-restarts.md)
(issue #31), first half (PR C1). Nothing calls this code yet. The Operator
behaves exactly as before. The second half (PR C2) puts the rendered
configuration into the pod templates and uses these pieces.

## What

In `pkg/configuration/rendered.go`, with table-driven tests:

- `Sources`: what the Operator reads from the tenant's Secrets to render
  `config.env`. That is the configuration Secret's `config.env` and the
  Secret keys that `spec.env` refers to through `valueFrom`. A key, or a
  whole Secret, that does not exist is recorded as absent.
  - `CollectSources` reads them. Each Secret is read once.
  - `Hold(applied, fresh)` keeps every value the applied configuration
    already used. A source it did not use (a new reference, another
    configuration Secret) comes from fresh.
- `Render(tenant, sources)`: the `config.env` of the servers, as the init
  container builds it today (`GetFullTenantConfig`), and its hash (16 hex
  digits of SHA-256). No root user or no root password is an error now,
  where the init container stopped before.
- `Decide(tenant, applied, fresh, confirmed)`: the configuration for the
  pod templates, and the hash of a newer one that waits for confirmation.
- `RenderedSecret`: the immutable Secret `<tenant>-config-<hash>`, owned
  by the Tenant, with `config.env` and the sources it was rendered from
  (`sources.json`). `SourcesFromSecret` reads them back.

In the API:

- `TenantStatus.configuration`: applied hash, pending hash, pending since,
  message. It is generated into the deepcopy, the apply configurations
  and both copies of the Tenant CRD.
- The annotation `v1.min.io/apply-configuration` (confirmation) and the
  label `v1.min.io/rendered-configuration` (on the rendered Secrets).

## How `Decide` chooses

| Situation | Configuration in the templates | Pending |
|---|---|---|
| no configuration applied yet (first render, Operator upgrade) | from the Secrets as they are | - |
| the Secrets give the same configuration | from the Secrets as they are | - |
| a Secret changed, not confirmed | the applied values, with the current Tenant | hash of the new one |
| a Secret changed, the annotation has its hash | the new one | - |
| a Secret changed, the annotation has another hash | the applied values | hash of the new one |
| the Tenant changed (literal env, pools, KES, a new reference) | at once, with the applied values of the old references | as above |
| a Secret change leaves a required value out | the applied values | an error message, no hash |
| not even the applied values render | error: nothing is written | - |

A change that gives the same `config.env` (a comment in the configuration
Secret, an unused key) is not a change. Its hash is the applied one.

## Why

Alexander, 2026-12-07: a change of a referenced Secret is applied only on
confirmation (note 22). Alexander, 2026-12-08: the rendered configuration
keeps a snapshot of its sources. The open question was a Tenant change
made while a Secret change waits for confirmation. Rendered from the
Secrets as they are, it would apply the unconfirmed rotation along with
the Tenant change. With the snapshot, the Operator renders the Tenant
change with the values already applied, and the rotation keeps waiting.

## Why not the obvious alternatives

- **Hold Tenant changes while a Secret change waits.** It is simpler, but
  a change of a literal env value, a pool or KES would stop for a reason
  the user cannot see in the Tenant. The snapshot needs no such rule.
- **Keep only the hash of the applied configuration, not its sources.**
  A hash cannot be rendered again with a changed Tenant, so it leads back
  to the alternative above.
- **Hash the sources together with `config.env`.** Then a comment in the
  configuration Secret would name another Secret, change the pod template
  and restart every server, with nothing changed for MinIO. The name hashes
  only `config.env`. The sources stored with it are those of its first
  render. A later render with the same result reuses the Secret.
- **Copy whole referenced Secrets into the snapshot.** Only the keys that
  `valueFrom` names are needed. The rest of those Secrets may be
  unrelated, and copying them would spread them.
- **An absent optional reference recorded as nothing.** A Secret created
  later would then come in as a new source, at once, without
  confirmation. It is recorded as absent and held like a value.
- **Regenerate the CRD as a whole.** As in note 24, `make regen-crd` drifts
  (Kubernetes 1.35 pod fields, the PolicyBinding version annotation, the
  helm `installCRDs` condition). Only the `status.configuration` block is
  taken, in both copies of the Tenant CRD. The generated apply
  configuration also picked up the comment of `podsUpdated` from #36.

## Verification

On media-gw, Go 1.27.4:

- gofumpt, `go build ./...` and `go vet` are clean.
- golangci-lint v2.15.0 reports 0 issues.
- `go test -race ./pkg/configuration/ ./pkg/apis/...`: ok,
  `pkg/configuration` 87.7 % of statements covered.
- The sidecar module (`replace` to the root) builds, vets and passes its
  tests.
