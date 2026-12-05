# 02 - Release images from source

## Problem

Upstream published the Operator and its sidecar with goreleaser
(`.goreleaser.yml`, `sidecar/.goreleaser.yml`) to `quay.io/minio/*` and
Docker Hub, from `./Dockerfile` and `./sidecar/Dockerfile`:
`ubi9/ubi-minimal:latest` and `ubi9/ubi-micro:latest`, not pinned, and
Go 1.23. The upstream repository is archived, its workflows publish to
MinIO's registries, and the last images (`operator:v7.1.1`,
`operator-sidecar:v7.0.1`) cannot carry any fix of this fork. The
copies in `ghcr.io/aursu/minio/operator:v7.1.1` and
`ghcr.io/aursu/minio/operator-sidecar:v7.0.1` are the upstream images,
unchanged.

## Change

- `Dockerfile.release`: one build stage compiles both binaries, with
  the ldflags goreleaser used (`pkg.Version` without the leading `v`,
  `pkg.ReleaseTag`, `pkg.CommitID`, `pkg.ShortCommitID` with 8
  characters, `pkg.ReleaseTime` = commit time) and `-trimpath -s -w`.
  `GOTOOLCHAIN=local` keeps the pinned Go. Two targets, `operator` and
  `sidecar`, on Rocky Linux 9 ubi-micro, with the same entrypoints
  (`/minio-operator`, `/minio-operator-sidecar`) and the CA bundle path
  of the upstream images. The images run as root, as upstream did; the
  Operator's Deployment and the Tenant StatefulSets set the user.
- Pinned by digest, the same pins as `aursu/minio`'s `Dockerfile.release`:
  `golang:1.27.4`, `rockylinux:9.9-minimal` (CA bundle),
  `rockylinux:9-ubi-micro`.
- `.github/workflows/release-image.yml`: on a tag `v<x.y.z>-aursu.<N>`
  it builds both targets, checks the version stamp
  (`<binary> version <x.y.z>-aursu.<N> - <short commit>`) and pushes
  `ghcr.io/aursu/minio/operator:<tag>` and
  `ghcr.io/aursu/minio/operator-sidecar:<tag>`. The image pushed is the
  image checked. (2026-12-05: since note 09 a separate `publish` job pushes
  both images or none; since note 16 the tag is also checked against the
  chart and manifest versions.) There is no `:latest`: a cluster pins a release and its
  digest. On a pull request that touches the images or the Go modules, it
  builds and checks only.
- Platforms: `linux/amd64` only (upstream also built arm64, ppc64le,
  s390x). Add them when a cluster needs them.

The upstream goreleaser workflow stays as it is: it still builds
snapshots on pull requests and publishes nothing.

## Tests

- Local build of both targets with `RELEASE=v7.1.1-aursu.0`:
  `minio-operator version 7.1.1-aursu.0 - 34dc3980` and
  `minio-operator-sidecar version 7.1.1-aursu.0 - 34dc3980`.
- The workflow itself runs on this pull request (build and check only).
