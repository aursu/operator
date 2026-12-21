# 71 - the Operator's own documents checked against the code

## Problem

The documents in this repository (README.md, UPGRADE.md, `docs/*.md`, the chart
READMEs, the STS example's README and the comments in both charts'
`values.yaml`) were upstream's text with the fork's names put in. Checked claim by
claim against `v7.1.1-aursu.17`, many of them describe code that is gone or never
was: the Operator Console, the kubectl plugin, a PVC pair for metrics and logs,
the Operator mounting CAs from `/tmp/certs`, expansion that recreates
StatefulSets and deletes PVCs, Services and StatefulSets named differently from
`names.go`, `kes tool`, `spec.kes.metadata`, `spec.kes.configSecret`.

## Change

Text and comments only; no template, manifest field or code changes. `helm
template` of both charts (also with `tenant.sideCars` set) and `kubectl
kustomize examples/kustomization/base` render byte for byte as before.

- **Names from the code.** Services `minio`, `<tenant>-console`, `<tenant>-hl`;
  StatefulSet `<tenant>-<pool>`; CSR `<tenant>-<namespace>-csr`; the automatic
  certificate's names `*.<tenant>-hl.<ns>.svc.<domain>` and `*.<ns>.svc.<domain>`
  (README, operator-fields, custom-name-templates, DECOMISSION, nginx-ingress,
  cert-manager, examples, chart comments).
- **Behaviour from the code.** Expansion adds one StatefulSet and restarts the
  existing servers together, no PVC is deleted, the wildcard certificate covers
  new pools (expansion.md, with the measured 10 s from `fork/install.md`). The
  Operator trusts `operator-ca-tls-*` secrets read through the API, without a
  restart (operator-tls.md, cert-manager.md, examples.md). The Tenant's own
  labels and annotations do not reach the pods (operator-fields.md, the base
  example's comment). `spec.externalCertSecret` and `requestAutoCert` combine.
  `certExpiryAlertThreshold` only filters the fixed 10-29 / 1-9 / expired bands.
  The pool-size rule is MinIO's parity check, not multiples of the first pool.
- **Missing and dead.** env-variables.md gains `TENANT_MINIO_IMAGE`,
  `TENANT_KES_IMAGE`, `MONITORING_INTERVAL`, `PROMETHEUS_NAMESPACE`,
  `PROMETHEUS_NAME` and the EKS signer, and loses `SUBNET_BASE_URL` (read by no
  code); the chart comment for `MINIO_OPERATOR_RUNTIME` goes (read by no code).
- **Versions.** Kubernetes 1.30 and cert-manager v1.13 (the tests' v1.13.2) in
  cert-manager.md and lets-encrypt.md; `?ref=<release>` on every remote
  kustomization; the MetalLB 0.12 manifests become a link to MetalLB's install
  page.
- **Links.** Upstream min.io/docs.min.io, minio/minio and minio/kes links go to
  the fork's site, aursu/minio and the KES docs; the Slack badges go; the
  `tenant_crd.adoc` anchors use the generated ids.
- **custom-name-templates.md** says the feature is not reachable (see below) and
  describes the template fields as the code fills them.
- **STS example.** README says how to build the client images (no registry
  serves `miniodev/operator-sts-example`) and drops the JavaScript client, whose
  Dockerfile copies files the repository never had.

## Why not the alternatives

- **Rewrite or delete the upstream documents.** They are linked from the site
  and from users' bookmarks; correcting them keeps the links and leaves a smaller
  review.
- **Fix the code findings in the same change.** They change behaviour and need
  their own decision and tests; they are listed here instead.

## Found in the code, not changed here

- `--hosts-template` is unreachable: `minio-operator --hosts-template x
  controller` and `minio-operator controller --hosts-template x` both exit with
  `flag provided but not defined: -hosts-template` (`.17` image). The Go flag is
  registered in `pkg/controller/controller.go`, but `minio/cli` parses the
  arguments first and `flag.Parse` stops at `controller`. The template also
  numbers hosts across pools (`{4...7}` for a second pool), while each pool's pods
  count from 0.
- The tenant chart renders `spec.sideCars` twice
  (`helm/tenant/templates/tenant.yaml`, two `with (dig "sideCars" ...)` blocks):
  any non-empty `tenant.sideCars` gives a duplicate key.
- `MINIO_CONSOLE_TLS_ENABLE` in `resources/base/deployment.yaml` is read by no
  code.
- The comment in `pkg/controller/sts.go` says STS is disabled by default; the
  code enables it. `types.go` says a pool name is generated when omitted; the CRD
  requires it. The CRD comment on `kesSecret` links upstream's deleted
  `kes-secret.yaml`.
- `examples/kustomization/sts-example`: `sample-data` runs `minio/mc` from Docker
  Hub (the tests replace it); the cert-manager tenant moves to `minio-tenant-1`
  while its certificate names `tenant-certmanager`, and the client expects a CA
  secret nothing creates.

## Not decided here

- nginx-ingress.md: `rewrite-target: /` with `path: /`, timeouts written as
  `"60s"`, snippet annotations and `kubernetes.io/ingress.class` need a run
  against ingress-nginx; the project itself is retired upstream.
- README.md's DirectPV StorageClass sample (`kubernetes.io/no-provisioner`).
- pod-security-policy.md stays as upstream history (PodSecurityPolicy was
  removed in Kubernetes 1.25).
