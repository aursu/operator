# 67 - the CI pulls its Docker Hub images from a ghcr mirror

Date: 2026-12-17, rebased on `v7.1.1-aursu.15` and re-checked 2026-12-19.

## Problem

The CI of the `v7.1.1-aursu.12` release pull request (#76) failed three
times in a row, before any code was built. Docker Hub refused GitHub's
runners two images that the CI pulls without a login:

- `tonistiigi/binfmt:latest`, from `setup-qemu-action` (goreleaser):
  `429 Too Many Requests`;
- `moby/buildkit:buildx-stable-1`, from `setup-buildx-action` (the
  `images` job of the Kind tests): `incorrect username or password`, then
  `too many failed login attempts for username or IP address`.

None of our workflows logs in to Docker Hub. The runners share their
addresses with every other GitHub user, so Docker Hub counts and blocks
pulls that are not ours. The failing `images` job skipped every Kind test.
A fourth run, hours later, passed. The tag's "Release images" uses the same
`setup-buildx-action` and could have failed the same way.

The CI pulls these images from Docker Hub:

| Image | Used by |
|---|---|
| `moby/buildkit:buildx-stable-1` | `setup-buildx-action`: goreleaser, Kind tests (`images`), Release images |
| `tonistiigi/binfmt:latest` | `setup-qemu-action`: goreleaser |
| `golang:1.27.5` | `Dockerfile.release`, build stage |
| `kindest/node` | every Kind test: `v1.30.10` (floor), the kind default (`v1.37.0`) otherwise |

`binfmt:latest`, `buildx-stable-1` and the default Kind node were not
pinned.

## Change

- `.github/mirror-images.txt`: the images above, each as
  `<path>:<tag>@<digest>`, with exact tags: `buildx-stable-1` and `latest`
  are `moby/buildkit:v0.35.2` and `tonistiigi/binfmt:qemu-v10.2.3` today
  (same digests).
- `.github/mirror-images.py` (Python 3, standard library only): copies each
  line to `ghcr.io/aursu/mirror/<path>:<tag>` with `crane copy`
  (go-containerregistry `v0.22.1`) and checks that the mirror serves the
  listed digest for the tag. Every line is tried; a malformed line or a
  failed copy is a GitHub annotation on its line of the list, the step
  summary gets a table of the images, and the exit code is 1 if any line
  failed. Outside Actions it prints `file:line: message` and the table.
- `.github/workflows/mirror-images.yml`: installs crane, logs in to ghcr.io
  and runs the script. It runs by hand and on a push that changes the list,
  the script or the workflow.
- The CI takes the images from the mirror, by digest:
  - `setup-buildx-action`: `driver-opts: image=ghcr.io/aursu/mirror/moby/buildkit:v0.35.2@sha256:806a47f6…`
    (goreleaser, Kind tests, Release images);
  - `setup-qemu-action`: `image: ghcr.io/aursu/mirror/tonistiigi/binfmt:qemu-v10.2.3@sha256:400a4873…`;
  - `Dockerfile.release`: `FROM ghcr.io/aursu/mirror/library/golang:1.27.5@sha256:69a66737…`,
    the digest it had. Docker Hub has since rebuilt the `1.27.5` tag
    (`sha256:4e7a11d2…` on 2026-12-19) and still serves the old digest; the
    build stays on the digest it was released with, so the binary does not
    change here;
  - `testing/kind-config-floor.yaml`: `kindest/node:v1.30.10`, the digest of
    the tag;
  - `testing/kind-config.yaml`: `kindest/node:v1.37.0`, now pinned. It was
    the default of the kind binary on the runner, so the Kubernetes version
    of the tests followed the runner image. Now it changes only when we
    change it.

The mirror packages must be **public**: a Kind node and buildx pull them
without a login. The packages the workflow created from this public
repository were public at once: on 2026-12-19, right after the first run,
an anonymous request for each tag's manifest answered 200, with no change
in the package settings. If a package ever answers 401 or 403, its owner
sets it public in its settings.

A new version of an image (a Go bump, a new Kind node): add its line to the
list, let the mirror workflow run, then change the reference.

## Why not the obvious alternatives

- **The copy loop as bash inside the workflow** (the first version of this
  change). It worked, but parsing, copying, checking and reporting were one
  block of regular expressions and `BASH_REMATCH`; the script names each
  step, can be run and tested outside Actions, and points an error at its
  line of the list.
- **Log in to Docker Hub with a token.** That is the smallest change, but
  the CI still depends on Docker Hub, its limits and its outages. It also
  needs an account and a secret that someone must keep.
- **A public pull-through mirror** (`mirror.gcr.io`,
  `public.ecr.aws/docker/library`). There is nothing to maintain, but the CI
  then depends on someone else's service. Such a mirror serves the popular
  images and may not have all of ours, such as `kindest/node` or `binfmt`.
- **Re-run until Docker Hub answers.** The #76 runs did that. A release then
  waits on Docker Hub, and a failed tag run leaves the tag without images.

## Not in this change

- Images that pods pull inside the Kind cluster from Docker Hub: `vault:1.13.3`
  (`examples/vault/deployment.yaml`, test-kes) and `ubuntu`, not pinned
  (`testing/configurations/debug-pod.yaml`). They go through the same
  runner addresses.
- The `ubi-micro` and `rockylinux` base images come from quay.io, not from
  Docker Hub. Their weekly rebuild (note 18) is a separate problem.
- `aursu/minio`'s `Dockerfile.release` also builds `FROM golang`, from
  Docker Hub.

## Tests

- The mirror workflow ran on the branch push (run 50500535117,
  2026-12-19): five copies, no error, each checked against its digest by
  the workflow.
- Each tag of the mirror serves the digest in the list
  (`docker buildx imagetools inspect` from the build host), and an
  anonymous request for each manifest answers 200.
- actionlint 1.7.12: the new workflow is clean; the other workflows report
  the same 24 findings as `master` (old `checkout@v3`,
  `setup-qemu-action@v2`).
- The pull request's CI (goreleaser, Kind tests, Release images) pulls
  these images only from the mirror.
