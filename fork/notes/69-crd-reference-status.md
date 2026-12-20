# 69 - the CRD reference with status, generated and checked in CI

Date: 2026-12-20.

## Problem

`docs/tenant_crd.adoc` and `docs/policybinding_crd.adoc` are the reference
for the two custom resources. `make regen-crd-docs` generates them from the
types in `pkg/apis`, but nothing ran it after upstream 7.1.0 (2025-04-18):

- `spec.pools[].terminationGracePeriodSeconds` (upstream #2443) and the
  fork's status types were missing;
- the configuration excluded every field named `status` (`ignoreFields:
  "status$"`), so neither reference described the status at all: the
  Tenant's 18 status fields (state, health, drive counts, usage,
  certificates, pools, the fork's `restart` and `configuration`);
- the Makefile installed `crd-ref-docs@latest`, so the output could change
  with no change here.

Four status fields had no description (`currentState`,
`availableReplicas`, `revision`, `syncVersion`), and `provisionedBuckets`
carried the description of `healthMessage` above its own. The code shows
that some status fields are never written:

- `status.revision` stays 0; `pkg/resources/statefulsets` copies it into
  the `min.io/revision` annotation of the pool StatefulSets;
- the PolicyBinding status (`currentState`, `usage.authotizations`) is
  not written anywhere.

## Change

- `Makefile`: `crd-ref-docs` pinned to v0.3.0 (`CRD_REF_DOCS_VERSION`).
- `docs/templates/config.yaml`: `status$` no longer ignored;
  `kubernetesVersion` 1.23 -> 1.35, the version of `k8s.io/api` in
  `go.mod` (v0.35.3), for the links to the Kubernetes API reference. Every
  anchor the reference links to is on the v1.35 page as it was on v1.23,
  except `podmanagementpolicytype-v1-apps` and `pullpolicy-v1-core`, which
  neither page has.
- Comments of the status fields, which the generator turns into the
  descriptions (`pkg/apis/minio.min.io/v2/types.go`,
  `pkg/apis/sts.min.io/v1beta1/types.go`), say who writes each field and
  when:
  - `currentState`: the step the Operator last reached, `Initialized` when
    done; written when it changes;
  - `availableReplicas`: the sum of the pool StatefulSets' available
    replicas, written with `currentState`; the provisioning and waiting
    states write 0;
  - `revision`, the PolicyBinding status: not written by the Operator;
  - `syncVersion`: the version of the tenant upgrades applied (`v6.0.0`);
    a tenant without it is taken as new; below `v5.0.0` it is refused;
  - `provisionedUsers`: while true no users are created, so a user added
    to `spec.users` later is not created;
  - `provisionedBuckets`: set once a bucket was created, read by nothing;
    the missing buckets of `spec.buckets` are created on each pass.

  Only comments change. The CRD manifests are generated with
  `maxDescLen=0` and carry no descriptions, so they and the binaries stay
  as they are.
- Both references regenerated: the Tenant reference has 27 types and 159
  fields (before: 23 and 127), the PolicyBinding reference 6 and 16
  (before: 5 and 13).
- `.github/crd-docs-check.py` (Python 3, standard library only) runs
  `make regen-crd-docs` and fails when either reference changes;
  `.github/workflows/crd-docs.yml` runs it on pull requests and pushes to
  `master` that touch the types, the references, the templates, the
  Makefile or the check itself.

## Why not the obvious alternatives

- **Status descriptions written on the documentation site.** The site
  copies this reference (`aursu/docs`, `sync-minio-operator-crd.sh`); text
  kept there would drift from the code the way the reference did. A comment
  on the field is next to the code that a change would touch.
- **A check that lists the fields instead of regenerating.** It would catch
  a missing field but not a changed description or type; regenerating and
  comparing catches both, with the same tool that writes the files.
- **Generating in CI and committing the result.** A workflow that commits
  needs write access and hides the change from the review of the pull
  request that caused it.

## Not in this change

- **The CRD manifests are behind `k8s.io/api` v0.35.3.** `make regen-crd`
  on `master` adds pod fields that the newer Kubernetes API brought to the
  Tenant CRD (env `fileKeyRef`, projected `podCertificate`, container
  `stopSignal`, `restartPolicyRules`): the manifests were not regenerated
  when the dependencies were raised (2026-12-03). Kept separate: it changes a
  shipped manifest. The target also drops the `{{ if
  .Values.operator.installCRDs }}` wrapper of the Helm copy, so its output
  cannot be committed as it is. No CI check for the manifests until that is
  fixed.
- `AuditConfig` is in the types but no field uses it, so the reference
  does not show it; `TenantList` has no `+kubebuilder:object:root` marker
  and is not shown either.
- The PolicyBinding CRD also serves `v1alpha1` (same schema, not the
  storage version); the reference covers `v1beta1`.
- The documentation site (`aursu/docs`) takes the reference from the
  Operator release it names: its own change follows the next release.

## Tests

On the build host, `golang:1.27.5`:

- `make regen-crd-docs` with the pinned version; the field check: every
  json field of the Go structs (160) is in the references, none extra,
  except the two types above.
- `.github/crd-docs-check.py`: exit 1 with the diff on the tree with the
  new comments and the old references; exit 0 after regeneration.
- `gofmt -l` on the two type files: clean; `ruff check` and
  `ruff format --check` on the script, `actionlint` 1.7.12 on the
  workflow: clean.
