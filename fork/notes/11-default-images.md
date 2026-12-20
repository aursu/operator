# 11 - Default images: the fork's own, or ones that are still served

## Problem

The images the Operator uses when nothing names one were upstream's, and
some of them can no longer be pulled:

| Default | Was | Status |
|---|---|---|
| Sidecar and init container of tenant pods (`DefaultSidecarImage`) | `quay.io/minio/operator-sidecar:v7.0.1` | pullable, but **upstream's**: without the fixes of notes 01 and 08 |
| MinIO of a Tenant without `spec.image` (`DefaultMinIOImage`) | `minio/minio:RELEASE.2025-04-08T15-41-24Z` | docker.io denies it: such a Tenant cannot start |
| KES (`DefaultKESImage`) | `minio/kes:2025-03-12T09-35-18Z` | docker.io denies it |
| Helm `operator.image` | `quay.io/minio/operator:v7.1.1` | upstream's Operator |
| Helm `tenant.image` | `quay.io/minio/minio:RELEASE.2025-04-08T15-41-24Z` | 401 |
| kustomize `resources/base/deployment.yaml` | `minio/operator:v7.1.1` | docker.io, upstream's Operator |

The sidecar is the one that matters most. The Helm chart sets
`OPERATOR_SIDECAR_IMAGE` only when `operator.sidecarImage` is set, and it
is empty by default. An install of `v7.1.1-aursu.1` without that value
runs the fork's Operator with upstream's sidecar: `valueFrom` in
`spec.env` reaches MinIO as an empty string again, which is the defect
note 01 fixed, and nothing reports it.

## Change

- **Sidecar.** `statefulsets.ResolveSidecarImage(override, releaseTag)`:
  - `OPERATOR_SIDECAR_IMAGE`, if set, wins, as before;
  - otherwise a release build (tag `v<x>.<y>.<z>-aursu.<N>`, stamped by
    `Dockerfile.release`) takes
    `ghcr.io/aursu/minio/operator-sidecar:<its own tag>`. A release
    publishes both images under one tag or neither (note 09), so that
    image exists;
  - otherwise (a development build, or any other tag) it is an error.

  `StartOperator` resolves the image before anything else, stops with
  the error if there is none, and logs the image and where it came from:
  `Sidecar image for tenant pods: <image> (from <source>)`.
- **MinIO.** `DefaultMinIOImage` =
  `ghcr.io/aursu/minio:RELEASE.2026-12-20T17-23-16Z.aursu.19`, the latest
  server fork release (aursu.8 up to `v7.1.1-aursu.5`, aursu.9 up to `.7`, aursu.11 in `.8`, aursu.14 in `.9`, aursu.15 in `.10`, aursu.16 in `.11` … `.13`, aursu.17 in `.14`, aursu.18 in `.15` and `.16`, aursu.19 from `.17`). Helm
  `tenant.image` the same.
- **KES.** `DefaultKESImage` = `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.1`,
  the release of the KES fork, aursu/minio-kes ([note
  66](66-default-minio-aursu18-kes-fork.md)). Up to `.14` it was
  `quay.io/minio/kes:2025-03-12T09-35-18Z`: the same upstream release, from
  the registry that still serves it (checked 2026-12-04: 200). The tenant
  chart's commented KES example names the same image.
- **Operator image.** Helm `operator.image` =
  `ghcr.io/aursu/minio/operator:v7.1.1-aursu.3`; the kustomize base the
  same. Both charts: `version: 7.1.1-aursu.3`, `appVersion:
  v7.1.1-aursu.3`, `sources` the fork. `aursu.3` is the release this
  change goes into.
- Comments in the charts' values describe the new defaults; examples
  with upstream digests are replaced by placeholders.

## Why not the obvious alternatives

- **A constant with the fork's sidecar tag**, raised before every
  release (upstream's `release.sh` did that with `sed`). Forgetting it
  once ships the previous sidecar under a new Operator, silently. The
  release tag is stamped by the build anyway, so the default follows it
  without anyone editing it.
- **A fallback image for development builds** (the last release's
  sidecar). Whatever it names is older than the build: the build would
  run with a sidecar that lacks its own changes, which is exactly the
  failure above. A development build is always run with
  `OPERATOR_SIDECAR_IMAGE` (the Kind tests set it on every install path),
  so the error costs nothing there and catches a wrong deployment at
  once.
- **Fixing only the Helm values.** The kustomize base and any manifest
  written by hand would still get upstream's sidecar.
- **The chart's operator tag from `.Chart.AppVersion`** in the template.
  It would save one line per release, but changes the template and the
  meaning of an empty `tag`. The tag is written out instead.

## Not done, and why

- **A release check that the chart versions, `operator.image.tag` and
  the kustomize image equal the tag.** Without it they are raised by hand
  before each tag; a mismatch installs the previous Operator from the new
  chart. Proposed separately. (2026-12-05: done in note 16, the release
  workflow's step "Versions in the charts and manifests".)
- `DefaultMinIOImage` is raised by hand when the server fork releases: it
  is another repository, so there is no build stamp to follow.
- `DefaultMinIOUpdateURL` pointed at `dl.min.io`, which no longer
  answers. It turned out to be dead code (the one caller always passes the
  Operator's own update endpoint) and was removed in note 14.
- `release.sh`, `.goreleaser.yml`, `sidecar/.goreleaser.yml` and the
  `Makefile` `TAG` still name upstream's registries. No fork workflow
  uses them. `release.sh` would now `sed` a constant that is gone.
- Examples under `examples/` and test manifests keep upstream image
  names, except the KES examples (note 66); the Kind tests set their
  images themselves (note 04).

## Tests

- `TestResolveSidecarImage`, 6 cases:
  - override wins over a release tag;
  - override on a development build;
  - a release build takes its own sidecar;
  - a development build without override fails;
  - an upstream-format tag (`v7.1.1`) fails;
  - `git describe` output past a tag fails.
- `go build ./...`, `go vet` and `go test` of `pkg/resources/statefulsets`,
  `pkg/apis/...` and `pkg/controller/...` pass (Go 1.27.4, build server);
  `gofmt -l` clean. The existing `TestEnsureDefaults` checks
  `DefaultMinIOImage` through the constant.
- The Operator binary at start-up, three builds (build server):
  - development build, no variable: stops with
    `Sidecar image: OPERATOR_SIDECAR_IMAGE is not set, and this operator
    build (tag "(no tag)") is not a release, so it has no sidecar image
    of its own`;
  - development build, variable set: `Sidecar image for tenant pods:
    minio/operator-sidecar:noop (from OPERATOR_SIDECAR_IMAGE)`, then goes
    on to the cluster connection;
  - build stamped `v7.1.1-aursu.3`: `Sidecar image for tenant pods:
    ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.3 (from operator
    release v7.1.1-aursu.3)`.
- Kind tests: every install path sets `OPERATOR_SIDECAR_IMAGE`, the Helm
  path sets both images, so they run as before. The Helm job lints and
  renders both charts with the new values.
