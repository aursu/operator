# 17 - Upstream documentation points to the fork

## Problem

The fork's own guides (`fork/install.md`, `fork/upgrade.md`, the notes) were
current at `v7.1.1-aursu.5`, but the upstream documentation kept in the
repository still installed upstream:

- `README.md` installed the Operator with
  `kubectl kustomize github.com/minio/operator?ref=v7.1.1` and a tenant from
  `github.com/minio/operator/examples/...`, and did not mention `fork/`.
  Upstream's Operator runs upstream's sidecar, which writes `spec.env`
  `valueFrom` values empty (note 01).
- `helm/operator/README.md`, `helm/tenant/README.md` and `NELM.md` added the
  chart index `https://operator.min.io/`: upstream's charts and images.
- `examples/kustomization/base/tenant.yaml` and `docs/tenant-creation.md` used
  `quay.io/minio/minio` images, which answer 401.
- `docs/env-variables.md` said that without `OPERATOR_SIDECAR_IMAGE` the
  sidecar is the Operator's own image, and `DEVELOPMENT.md` built one image
  with `make build`; since note 11 a release build takes its own release's
  sidecar and a development build does not start without the variable.
- `docs/*.md` and `README.md` linked `min.io/docs/...` (now redirected to
  upstream's commercial documentation) and `github.com/minio/operator`
  (archived); `docs/pod-security-policy.md` linked a file that never existed
  and describes an API removed in Kubernetes 1.25.
- `SECURITY.md` sent reports to upstream's addresses.
- `fork/upgrade.md` placed the one extra CRD field "in the probes"; it is
  `spec.pools[].terminationGracePeriodSeconds`
  (`git diff v7.1.1 -- resources/base/crds`, `types.go` `Pool`).
- Notes 02, 04, 07, 08, 11, 12, 16 said things that later notes changed.

## Change

- A short fork block at the top of `README.md`, both chart READMEs and
  `UPGRADE.md`, linking `fork/install.md`, `fork/upgrade.md`,
  `fork/README.md`. Commands install the fork: Kustomize from
  `github.com/aursu/operator?ref=<release>` (server-side apply), Helm from a
  checkout of the tag. `NELM.md` marks the remote index as upstream's.
- The base example and `docs/tenant-creation.md` use
  `ghcr.io/aursu/minio:RELEASE.2026-12-03T07-45-06Z.aursu.8`, the Operator's
  `DefaultMinIOImage`. CI is unaffected: it sets the tenant image itself
  (`testing/common.sh`, `apply_with_test_images`).
- `docs/env-variables.md` and `DEVELOPMENT.md` describe note 11's sidecar
  rule; the development build uses `Dockerfile.release` like the tests.
- Links to `min.io/docs/...` go to the same pages of the fork's documentation
  (`https://aursu.github.io/minio/`, every target checked: HTTP 200), links to
  files of `github.com/minio/operator` to this repository (every path checked
  in the tree). `docs/pod-security-policy.md` is marked as upstream history.
- `SECURITY.md` follows `aursu/minio`'s: private report by e-mail or GitHub
  Security Advisories.
- `fork/upgrade.md`: the CRD field corrected.
- The notes keep what they said; a dated line says what changed and where.

## Why not the obvious alternatives

- **Rewrite or delete the upstream documents.** They still describe the
  Operator correctly apart from where it comes from; a fork block and fixed
  commands keep the diff against upstream small and reviewable.
- **Write the release (`v7.1.1-aursu.5`) into the README commands.** Every
  release would have to change them, and the release check (note 16) covers
  `helm/` and `resources/` only. `<release>` with a link to the tags does not
  go stale; the guides in `fork/` carry the concrete tag.

## Tests

- `kubectl kustomize` of `github.com/aursu/operator?ref=v7.1.1-aursu.5`,
  `.../resources?ref=v7.1.1-aursu.5`: 9 objects each, image
  `ghcr.io/aursu/minio/operator:v7.1.1-aursu.5` (build server). The base
  example at that tag still rendered the `quay.io` image; fixed here.
- The release version check's pattern finds no fork release in the changed
  chart READMEs (they say `v7.1.1-aursu.<N>`).
- Links: every added `github.com/aursu/operator/(blob|tree)/master/...` path
  exists, every added `aursu.github.io/minio/...` page answers 200.
