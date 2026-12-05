# 16 - CI: release versions checked against the tag, informers checked in kind tests

## 1. A release tag must match the versions in the charts and manifests

### Problem

A release is bumped by hand in five places (note 11): `version` and
`appVersion` of both charts, `operator.image.tag` in
`helm/operator/values.yaml` (and its comments), and the Operator image of
the kustomize Deployment (`resources/base/deployment.yaml`). The release
workflow checked only the version stamp of the binaries, which comes from
the tag itself: a tag on a commit with a missed bump published images whose
chart and manifests install another release.

### Change

`release-image.yml` has a step "Versions in the charts and manifests", run
only for a release tag (a pull request comes before the release bump, and a
development build has no release to compare). It requires the exact lines
`version: <release without v>` and `appVersion: <release>` in both charts,
`tag: <release>` for the Operator image in `values.yaml`, and the Operator
image `ghcr.io/aursu/minio/operator:<release>` in the Deployment; and it
fails on any other fork release (`<x.y.z>-aursu.<N>`) written anywhere in
`helm/` or `resources/`. MinIO server tags (`RELEASE.<date>.aursu.<N>`) do
not match that form and are not checked.

### Why not the obvious alternative

- **Derive the versions from the tag at build time** (`helm package
  --version`, `kustomize edit set image`): the charts and manifests in Git
  are what Argo CD and `kubectl apply -k` install from the tag; they must
  carry the release themselves.

### Tests

The step's script, run with bash 5.2 on the release `.5` branch (passes),
on `master` before the bump with `v7.1.1-aursu.5` (fails on the charts),
with a non-existent `v7.1.1-aursu.50` (fails), and with an older fork
release added to a comment in `values.yaml` (fails, names the line).

## 2. Kind tests fail when an informer never syncs

### Problem

The defect of note 13 - an informer that drops the reflector's options and
never syncs under client-go's streaming list - showed nowhere in CI: the
tenants still came up, and the only trace was a warning in the Operator's
log every 10 s, `event bookmark expired`.

### Change

`check_informer_bookmarks` (`testing/common.sh`) reads the logs of every pod
in the `minio-operator` namespace and of the tenant pods' `sidecar`
containers and fails the test when one has `event bookmark expired`. It
runs in `check_tenant_status` right after the tenant is `Initialized`, when
the Operator has run for well over 10 s. All seven test scripts of
`kubernetes-tests.yml` pass through it (plain tenant, upgrade - checked
after the upgrade to the build under test, hotfix update, KES, cert-manager,
PolicyBinding, Helm).

### Why not the obvious alternative

- **A Go test against the fake clientset**: it does not do streaming lists
  (note 13), so it cannot show the defect.

### Tests

Shellcheck as in CI reports no new findings; the kind tests of this pull
request pass through the check.
