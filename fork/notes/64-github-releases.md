# 64 - GitHub Releases for the release tags

## Problem

The Releases page of aursu/operator was empty through `v7.1.1-aursu.13`
(2026-12-17). `release-image.yml` builds, checks and publishes both images,
but creates no Release object, and the annotated tags carry only their own
name as message. A reader who opens the repository sees no release, and what a
release changed is spread over `fork/notes/` and `fork/upgrade.md`.
aursu/minio has had Releases since its note 56 (2026-11-29).

## Change

- **`.github/workflows/github-release.yml`** creates the GitHub Release of a
  published tag `v<x.y.z>-aursu.<N>`:
  - title `<tag> — <summary>`, text from `fork/releases/<tag>.md` (line 1
    the summary, then the text);
  - then both images with the digest the registry serves for each
    (`docker buildx imagetools inspect`), and links to `install.md`,
    `upgrade.md` and `notes/` at that tag, each only if the tag has that
    path: `install.md` came in `.4`, `upgrade.md` in `.5`;
  - it refuses a tag that is not annotated, a missing text, and a tag whose
    images are not in the registry, so a Release never names an image that
    is not there;
  - an existing Release is left as it is, unless run with `update: true`.

  It runs in two ways:
  - **called** by `release-image.yml`, job `github-release` after `publish`,
    for a tag push, with `latest: true`;
  - **by hand** (`workflow_dispatch`, inputs `tag`, `latest`, `update`,
    defaults false), reading the texts from `master`: for the tags that
    have no Release yet, and for a text corrected later.
- **`release-image.yml`**, step "Versions in the charts and manifests": a
  release tag without `fork/releases/<tag>.md`, or with an empty summary
  line, fails the run **before** anything is published.
- **`fork/releases/`**: a README with the rules, and the texts of
  `v7.1.1-aursu.1` … `.13`, written for the people who run the Operator:
  what changed for a tenant or an administrator, what an upgrade from the
  previous release does, the pull request numbers. They are drawn from the
  notes and from `upgrade.md` as they stood at each tag; nothing in them is
  new. There is no `.2`: that tag tested the publish stage and was deleted
  (note 09).
- `fork/README.md`, "Releasing": the release text is part of the release pull
  request; after the tag the Release is created by the workflow.

**Limit.** "Release images" run again on a tag before `.14` fails its version
step: the tagged commit has no `fork/releases/<tag>.md`. Those images are
published and pinned by digest; their Releases are made by "GitHub Release"
run by hand, which reads the texts from `master`.

## Why not the obvious alternatives

- **Create the Releases from a workstation with `gh`.** The project's token
  cannot change this repository's contents; the workflow's own
  `GITHUB_TOKEN` can, and only its job gets `contents: write`.
- **The text from the tag message, as aursu/minio falls back to.** The
  messages of the existing tags are only their names, and rewriting a pushed
  tag would re-run "Release images" under the same name. A required file in
  the release pull request is reviewed with the release.
- **Check the text only in `github-release.yml`.** The images would already
  be published when it fails; checked in the image job, a tag without a text
  publishes nothing and is fixed before anything is out.
- **Name the files by release number, as aursu/minio does.** That number is
  per upstream version (`v7.1.1-aursu.<N>`); the full tag is known before
  tagging here, unlike aursu/minio's tag time.
- **A step in the `publish` job.** That job holds `packages: write`; a
  separate job, as a reusable workflow, keeps each permission in one place
  and lets the same code fill in old tags by hand.

## Tests

- `actionlint` 1.7.12 with shellcheck 0.10.0 on both workflows: no findings.
- The "Release text" step, taken from the workflow and run in bash 5 against
  a clone with every tag (`git fetch` and `docker buildx` stubbed): each of
  `.1` … `.13` gives its title and text with both image lines; a lightweight
  tag, an annotated tag without a text and `v7.1.1` are refused (15 of 15).
- After merge (#80), the hand run for `.1` created its Release with links to
  `fork/install.md` and `fork/upgrade.md`, which `.1` does not have: 404.
  The links were written for every tag without a check. Now each link is
  written only if `git cat-file -e <tag>:<path>` finds the path; the step
  run again against every tag: `.1` and `.3` link only `notes/`, `.4` also
  `install.md`, `.5` … `.13` all three, and every linked path exists at its
  tag.
- Then: `.1` run again with `update: true`, `.3` … `.12` with
  `latest: false`, `.13` with `latest: true`, in that order. The next tag
  exercises the called path.
