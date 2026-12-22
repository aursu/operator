# 74 — Charts, manifest and API comments: the findings of the docs audits

Date: 2026-12-22. The findings that the documentation audits (O1b, operator
note 71; the second audit's B1b, B2a and B4b, docs notes 63, 64 and 69) put in
the backlog "with the next Operator change". Each was checked again against
`master` after `v7.1.1-aursu.18`.

## What

**The tenant chart rendered `sideCars` twice.**
`helm/tenant/templates/tenant.yaml` had two `with (dig "sideCars" ...)` blocks,
one after `initContainers` and one at the end of the spec. Any non-empty
`tenant.sideCars` gave `spec.sideCars` twice; a strict YAML parser refuses
that, a lenient one keeps the later key. The second block is gone.
`helm template --set tenant.sideCars.resources.limits.cpu=1` now gives one
`sideCars` key; the default render does not change.

**A dead variable in the Kustomize install.**
`resources/base/deployment.yaml` set `MINIO_CONSOLE_TLS_ENABLE: "off"` on the
Operator container. No Go code and not the Helm chart read it; it is a leftover
of the Console that upstream embedded before 6.0. Removed.

**Chart comments.**
- `helm/tenant/values.yaml`: a stray `#   existingSecret: false` line at the
  end of the `configSecret` comment, removed; the `additionalVolumeMounts`
  example used the key `volumeMounts:`.
- `helm/operator/values.yaml`: the `sidecarImage` examples showed `pullPolicy`,
  which `operator-deployment.yaml` never reads; the init container and the
  sidecar take Kubernetes' default pull policy (`minio-statefulset.go` sets
  none). `serviceAccountAnnotations` is described as a map and defaulted to
  `[]`; the default is now `{}`. `with` skips both, so the render does not
  change.

**API comments and the generated CRD reference** (`docs/tenant_crd.adoc`,
regenerated with `make regen-crd-docs`; the CRD YAML carries no descriptions,
`maxDescLen=0`, and does not change):
- `doc.go`: the Operator "automatically converts" `/v1` tenants; the CRD serves
  only `v2` and nothing converts.
- `configuration` was marked *Optional*; `Tenant.Validate` refuses a Tenant
  without it (`helper.go`).
- `users` and `buckets` carry `+deprecated`, which the reference does not show;
  their text now says so, and that the Operator still applies them
  (`operator.go`, `tenant_sync.go`).
- The certificate `type` was marked *Required* and said "Specify
  `kubernetes.io/tls`". It is optional (`omitempty`) and selects the keys the
  Operator reads (`minio-statefulset.go`): `tls.crt`/`tls.key` for
  `kubernetes.io/tls`, plus `ca.crt` for `cert-manager.io/v1` and `v1alpha2`,
  `public.crt`/`private.key` otherwise.
- `certConfig` named `spec.autoCert`; the field is `requestAutoCert`.
- The pool name "is generated when omitted"; the CRD requires it.
- `servers` "minimum `2`" and "`servers X volumesPerServer` greater than `4`":
  `Pool.Validate` (`helper.go`) takes any count from `1`, and only a pool of `2`
  servers needs at least `4` volumes, of `3` servers at least `6`.
- The pool's `securityContext` and `containerSecurityContext` "support only"
  listed fields. The Operator uses each as given, in place of its default
  (`poolSecurityContext`, `poolContainerSecurityContext`); the pod context gets
  `fsGroupChangePolicy: OnRootMismatch` when it has none, and the container
  context applies to the MinIO container, the init container and the sidecar.

**A code comment.** `pkg/controller/sts.go`: `STSEnabled` said STS is disabled
by default; `IsSTSEnabled` returns true when the variable is unset.

## Why not the obvious alternatives

- **Keep the first `sideCars` block or the second.** The first sits next to
  `initContainers`, where the other pod-level lists are; the second sat after
  the KES block. The output is the same either way.
- **Change the `+optional` marker of `configuration`.** That would change the
  CRD schema: an existing Tenant without `configuration` would be refused by
  the API server instead of reported in its status. The comment is enough here.
- **Fix `--hosts-template` and the sidecar's exit on SIGTERM** (the other
  backlog rows from the same audits). Each changes behaviour and needs a
  decision of its own; they stay in the backlog.

## Tests

On the build host:
- `helm template` (alpine/helm 3.17.3) of both charts and `kustomize build`
  (kustomize v5.7.1) of `resources`, before and after: the operator chart and
  the default tenant render are identical; with `tenant.sideCars` set, one
  `sideCars` key instead of two; Kustomize loses only the two lines of
  `MINIO_CONSOLE_TLS_ENABLE`.
- In `golang:1.27.5`: `make regen-crd-docs`, `go build ./...`, `go vet ./...`,
  `go test ./pkg/...`, `gofmt -l`, golangci-lint v2.15.0 (0 issues).
