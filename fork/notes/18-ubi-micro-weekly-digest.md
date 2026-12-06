# 18 - the ubi-micro base image digest is served for a week

Date: 2026-12-06.

## What

`Dockerfile.release`: the base image of both release images moves from
`quay.io/rockylinux/rockylinux:9-ubi-micro@sha256:223e4ec8…` to
`@sha256:56beb286…`, the digest the tag names since 2026-12-06 08:37 UTC.
A comment at the `FROM` line says why the digest goes stale.

## Why

The release of `v7.1.1-aursu.6` (run `47633130802`, tag pushed on
2026-12-06 at 09:26 UTC) failed before compiling:
`quay.io/rockylinux/rockylinux:9-ubi-micro@sha256:223e4ec8…: not found`.
Nothing was published (both images or neither, note 09).

Rocky Linux rebuilds `9-ubi-micro` every week and the registry stops
serving the manifest it replaced. Quay's tag history:

| digest | named by `9-ubi-micro` | served on 2026-12-06 |
|---|---|---|
| `9d483f0d…` | 2026-11-22 07:50 – 2026-11-29 08:23 UTC | no |
| `223e4ec8…` | 2026-11-29 08:23 – 2026-12-06 08:37 UTC | no |
| `56beb286…` | since 2026-12-06 08:37 UTC | yes |

There is no versioned `ubi-micro` tag (only `8-`, `9-` and
`10-ubi-micro`). So a digest pinned here works for at most a week:
a release built after the next rebuild fails the same way until the
digest is bumped. The `ca` stage's `9.9-minimal` digest is a versioned tag
and still resolves.

`aursu/minio`'s `Dockerfile.release` has the same pin and needs the same
bump before its next release image build.

## Alternatives rejected

- **The tag without a digest:** the build would take whatever Rocky
  published last; pins stay exact, and a stale pin is bumped.
- **A versioned Rocky image instead of ubi-micro** (`9.9-minimal`): a
  larger image with a package manager. The release images use ubi-micro,
  as upstream's did (ubi9 ubi-micro), with the same pins as aursu/minio
  (note 02).
- **A copy of the base image in the fork's own registry**, which would not
  disappear: that is the registry work planned for after the current
  release wave.

## Tests

`docker buildx imagetools inspect` on the new digest: a manifest list with
`linux/amd64`. The release image build runs in this pull request's CI.
