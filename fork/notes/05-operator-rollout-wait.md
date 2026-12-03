# 05 - The tests wait for the Operator's rollout, not for its pods

## Problem

Found by repeated runs of the Kind tests on the build server (2026-12-03,
first of five repetitions): `test-tenant-upgrade` failed after the
Operator upgrade although the upgrade itself had worked.

`install_operator` changes the Deployment's image and waits for
`rollout status` ("successfully rolled out"). Then it waited once more,
with `kubectl wait --for=condition=ready pod --selector name=minio-operator`.
At that moment the two pods of the previous Operator (v7.1.1) were still
there, `Completed`, and still matched the selector. Kubernetes deleted
them during the wait, and `kubectl wait` failed with
`pods "minio-operator-..." not found`; the new pods were Running and
ready. `install_operator_version` has the same wait.

## Change

Both functions wait with
`kubectl -n minio-operator rollout status deployment/minio-operator`:
it waits until the new replicas are available and the old ones are gone,
and it is not confused by pods that disappear. The Deployment is named
`minio-operator` in the kustomize resources and in the Helm chart.

The `key` / `value` assignments in both functions only served that
selector and are removed; `install_tenant` and `check_tenant_status` set
their own before they use them.

## The upgrade test's starting release

On #5 (2026-12-03) the upgrade test asked the GitHub API for upstream's
latest release (`releases/latest`); the unauthenticated runner got a
278-byte answer without `tag_name` (a rate limit, most likely), the
version became `null`, and `kubectl apply -k ...?ref=vnull` failed. The
test now starts from `UPSTREAM_OPERATOR_RELEASE` (7.1.1) in
`testing/common.sh`: upstream is archived, its last release will not
change, and the test no longer depends on the API. An explicit lower
version still overrides it.

## Tests

- shellcheck v0.10.0 with the CI's exclusions: 0 findings before and
  after.
- The Kind tests run on this pull request; repeated runs on the build
  server follow.
