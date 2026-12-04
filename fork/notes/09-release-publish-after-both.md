# 09 - A release publishes both images or none

## Problem

In the release workflow of note 02, each job of the matrix (operator,
sidecar) built its image, checked it and pushed it on its own. With
`fail-fast` the other job was cancelled when one failed, but not if it
had already pushed. A release could end up with the Operator image and
without its sidecar, or the reverse, and a Tenant on that release would
not start its pods.

The first tag pushed (2026-12-03, run 47190222422, before this change;
the tag was deleted and its name `v7.1.1-aursu.1` reused for the first
published release) showed the shape of it. Both images built and passed the version check;
both pushes were refused by GHCR (`denied: permission_denied:
write_package`). Nothing was published only because both refusals came
at the same step; had one package accepted the push, the release would
have been half there.

## Change

`.github/workflows/release-image.yml` is split in two stages:

- **`image`** (matrix, operator and sidecar): build, check the version
  stamp, as before. For a tag it saves the checked image
  (`docker save`) and uploads it as the artifact `image-<target>`
  (one day). It no longer has `packages: write`.
- **`publish`** (tags only) `needs: image`: GitHub starts it only when
  every job of the matrix succeeded. It downloads both images, loads
  them, tags them `<image>:<tag>` and pushes both, then prints each
  digest. The images pushed are the bytes checked in the `image` jobs,
  not a rebuild.

Pull requests and `workflow_dispatch` on a branch run the `image` stage
only, as before.

## What it does not guarantee, and why

A registry has no transaction over two repositories: if the first push
succeeds and the second fails (a registry error, the package's access
settings), the first image is there under the tag. What the change
guarantees is that nothing is pushed until both images are built and
checked, and the push stage is one job: re-running it pushes both
again under the same tag, from the same artifacts.

Not chosen:

- **Pushing a temporary tag first, then retagging** would only move
  the same window to the retag.
- **`fail-fast: false`** keeps both builds running, but each would still
  publish on its own.

## Tests

- actionlint 1.7.7: no findings.
- This pull request runs the `image` stage (build and check of both
  images); `publish` is skipped on a pull request.
- The GHCR packages `aursu/minio/operator` and
  `aursu/minio/operator-sidecar` existed before the workflow and were
  not linked to this repository; they got write access for it (package
  settings, "Manage Actions access", 2026-12-03).
- The `publish` stage on a real tag: `v7.1.1-aursu.2` on this change's
  merge (run 47202689908, 2026-12-03) built and checked both images,
  then pushed both. That tag and its images were deleted afterwards, to
  start the releases again from `v7.1.1-aursu.1` with notes 08 and 10
  included.
