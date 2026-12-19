# 68 - weekly cleanup of the untagged package versions

Date: 2026-12-19.

## Problem

This repository's workflows push six container packages to ghcr.io:
`minio/operator` and `minio/operator-sidecar` (Release images) and the four
packages of the Docker Hub mirror (`mirror/moby/buildkit`,
`mirror/tonistiigi/binfmt`, `mirror/library/golang`, `mirror/kindest/node`,
note 67). A push that is repeated, or a tag that moves, leaves the earlier
manifest in the package as an untagged version. Nothing removes them.

Not every untagged version is garbage. ghcr.io stores each manifest of a
package as a version of its own. A multi-platform image is an image index
with a tag, and its platform manifests (and attestations) are untagged
versions the index refers to. The mirror's images are all such indexes. A
cleanup that deletes every untagged version, as
`actions/delete-package-versions` does with
`delete-only-untagged-versions`, would leave the mirror's indexes pointing
at manifests that are gone: every pull of them would fail.

## Change

- `.github/ghcr-cleanup.py` (Python 3, standard library only). For each
  package named on its command line:
  - lists the versions (REST API, all pages);
  - reads the manifest of every tagged version from the registry and, for
    an index, collects the digests it refers to, nested indexes included;
  - takes as unused a version that has no tag, that no tagged version
    refers to, and that is older than `--min-age-days` (7). The age keeps
    it away from a push in progress, whose manifests exist before its tag;
  - with `--delete` deletes them, otherwise only lists them.

  If the versions or a tagged manifest cannot be read, nothing in that
  package is deleted and the run fails. The step summary gets a table per
  package: versions, tagged, unused, deleted.
- `.github/workflows/ghcr-cleanup.yml`: Mondays 04:00 UTC with `--delete`;
  by hand it only reports unless its `delete` input is set. It uses
  `GITHUB_TOKEN` with `packages: write`, and names the six packages. A new
  package of this repository goes into that list.

One rule for the mirror follows from this: a tag of the
mirror is not pointed at a new digest. If it were, the old digest would
become untagged and, a week later, deleted, and an older commit that pins
it would no longer build. A new version of an image is a new line of
`.github/mirror-images.txt` (note 67).

## Why not the obvious alternatives

- **`actions/delete-package-versions` with `delete-only-untagged-versions`.**
  It does not look at what an index refers to, so it deletes the platform
  manifests of every multi-platform image (above).
- **A third-party cleanup action that knows about indexes.** It would run
  with the right to delete our packages; the decision it makes is about
  thirty lines, and a script in this repository can be read and tested.
- **One workflow for every package of the account**, with a personal
  access token that may delete packages. That token could delete any
  package of the account; each repository cleans up what it publishes, with
  its own `GITHUB_TOKEN`. The other repositories' packages are theirs.

## Not in this change

- The packages of the other repositories (`aursu/minio`, `aursu/mc`,
  `aursu/minio-kes`, ...).
- OCI referrers that no tagged version refers to: a manifest that names
  an image in its `subject` field and is in no tagged index would be taken
  as unused. **Corrected 2026-12-19:** the mirror does hold such manifests.
  The buildkit and binfmt indexes on Docker Hub carry one attestation
  manifest per platform, whose `subject` is that platform's manifest.
  ghcr.io has no referrers API, so the copy (`crane copy`) also pushed a
  fallback tag `sha256-<platform digest>` per platform: an index that lists
  the attestation (6 such tags in `mirror/moby/buildkit`, 8 in
  `mirror/tonistiigi/binfmt`). Each attestation is therefore referred to
  twice, by the image's index and by its fallback tag, and stays. The
  earlier text said that none of our workflows pushes such manifests.

## Tests

- Against a fake GitHub API and registry (build host, `python:3.12.8`):
  a single-platform image (only the old untagged version goes, the
  one-day-old one stays), a tagged index with two platform manifests and a
  nested index (all kept), an orphan index and its child (both go), a
  package whose tagged manifest answers 500 (reported, nothing deleted),
  150 untagged versions (pagination), `--min-age-days 0`, and no token
  (exit 2). A dry run deletes nothing; `--delete` deletes exactly the
  versions the dry run listed.
- ruff 0.8.6 (`check`, `format`), actionlint 1.7.12.
- On GitHub, 2026-12-19, a manual run without `delete` (run 50527164916):
  nothing unused in any of the six packages. The untagged versions are all
  referred to by a tagged version; `mirror/kindest/node`, for example, has
  2 tagged indexes and their 4 platform manifests (amd64, arm64 each).
  Whether `GITHUB_TOKEN` may delete shows only in the first run that
  deletes something.
