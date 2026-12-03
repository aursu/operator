# 10 - Kind tests run the images a release is built from

## Problem

The fork publishes the Operator and sidecar images built by
`Dockerfile.release` (note 02): Go and both base images pinned by
digest, Rocky Linux `ubi-micro`, the version stamped into the binaries.
The Kind tests ran different images: `install_operator` copied the
binaries of the `operator` and `sidecar` jobs (`make operator`, `make
sidecar`, the runner's Go) into the upstream `Dockerfile` and
`sidecar/Dockerfile`, on the unpinned
`registry.access.redhat.com/ubi9/ubi-micro:latest`. So the tests checked
the code, but not the image a Tenant would run: a fault in
`Dockerfile.release` (a missing CA bundle, a wrong entrypoint, a base
image that changed) would reach a release with every test green.

## Change

- **`images` job** (replaces the `operator` and `sidecar` jobs, after
  the same lint and vet jobs): builds `Dockerfile.release`, targets
  `operator` and `sidecar`, linux/amd64, as the release workflow does
  but without a release name (version `(dev)`), tags them
  `minio/operator:noop` and `minio/operator-sidecar:noop`, saves both
  in one archive and uploads it as the artifact `test-images` (one day).
  The build uses the GitHub Actions cache, per target.
- **Kind jobs** (all eight): `needs: images`; they download the archive,
  `docker load` it and set `TEST_OPERATOR_IMAGES_LOADED=true`, in place
  of downloading two binaries and fixing their modes.
- **`testing/common.sh`**: `install_operator` takes the loaded images
  when `TEST_OPERATOR_IMAGES_LOADED=true`; otherwise (a local run) it
  builds them with the new `build_operator_images`, from
  `Dockerfile.release` as well. Either way it loads them into Kind under
  the same tags as before, so nothing after it changes.

One build serves all eight Kind jobs, as the binaries did (note 07).

## Not done, and why

- **Building `Dockerfile.release` in each Kind job** is the obvious
  smaller change (only `common.sh` changes). It would compile both
  binaries eight times per run on runners without a Go cache.
- **The upstream `Dockerfile` and `sidecar/Dockerfile` stay**:
  `.goreleaser.yml` still names them, and removing goreleaser is a
  separate change. No workflow of the fork runs goreleaser to publish.
- **linux/amd64 only**, as the release. A local run on another
  architecture needs a Kind cluster of amd64 nodes.
- The test images are not the published bytes (the release stamps the
  tag into the binaries); they are built from the same Dockerfile, the
  same pinned inputs and the same commit.

## Tests

- actionlint 1.7.7 on `kubernetes-tests.yml`: no new findings (the
  remaining ones are the old `actions/checkout@v3`, now 17 instead of
  19).
- shellcheck v0.10.0 with the CI's exclusions on `testing/common.sh`:
  no findings.
- The Kind jobs of this pull request run on the new images.
