# 82 — CRD manifests regenerated, and checked in CI

Date: 2026-12-24. Backlog row "CRD manifests behind `k8s.io/api`" (found
2026-12-20, while the CRD reference was made checkable in note 69).

The Tenant CRD manifest (`resources/base/crds/minio.min.io_tenants.yaml` and
its Helm copy) was not regenerated when `k8s.io/api` went to v0.35.3
(`62fa9f2d`, 2026-12-03). The Pod fields that release added were missing from
its schema: env `fileKeyRef`, the projected volume source `podCertificate`,
the container's `stopSignal` and `restartPolicyRules`. The API server prunes
fields that a structural schema does not list, so these were dropped from a
Tenant without an error. The fork's status fields, added to the manifest by
hand, already matched what the generator writes.

The manifests were not regenerated earlier because `make regen-crd` could not
produce them as they are committed: it wrote the Helm copies without the
`{{ if .Values.operator.installCRDs }}` … `{{ end }}` wrapper, so the chart
would always install the CRDs.

## What changed

- `make regen-crd` writes each Helm copy inside the wrapper, with the release
  namespace, from the Kustomize copy. The generator's version and the list of
  CRDs are Makefile variables (`CONTROLLER_GEN_VERSION`, still v0.17.2, and
  `CRDS`).
- The manifests are regenerated: the Tenant CRD gains the four fields above
  (166 lines in each copy); the PolicyBinding CRD does not change.
- `.github/crd-docs-check.py` becomes `.github/crd-check.py`: it runs
  `make regen-crd-docs` and `make regen-crd` and fails when any file they
  write differs from the committed one. The workflow (`crd-docs.yml`) also runs
  on changes to the manifests; its name and its job's name are unchanged.

## Why not

- **A separate workflow for the manifests.** Both checks regenerate from the
  same types and need the same setup; one script with a table of targets and
  files keeps them in one place.
- **Removing the wrapper from the chart.** `operator.installCRDs` is a chart
  value users set; the target has to produce what the chart ships.

## Checked

On the build host: `make regen-crd` twice gives the same files; the Helm copy
of the Tenant CRD, without the wrapper and with `minio-operator` for the
release namespace, equals the Kustomize copy; `crd-check.py` passes on the
branch and fails (exit code 1) when a field is deleted from the Helm copy.
