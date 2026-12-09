# 34 - the release workflow reads `--version` without a pipe

Date: 2026-12-09. Alexander's decision of the same day for aursu/minio and aursu/mc,
applied to the Operator: fix the output, not the check. The binaries print their
version in one line, in one write, and the workflows read it whole, without a pipe.

## What

The "Version stamp" step of `.github/workflows/release-image.yml` read the version
like this:

```sh
version="$(docker run --rm "$TEST_TAG" --version | head -n 1)"
```

It now reads it whole:

```sh
version="$(docker run --rm "$TEST_TAG" --version)"
```

The comparison after it is unchanged: `<name> version <version> - <short commit>`.

## Why

- **The race.** The step runs under `set -euo pipefail`. `head -n 1` exits after
  the first line. If the writer still writes after that, it gets EPIPE (`docker
  run` relays the container's output). The pipeline then fails, and with it the
  step, although the version was right.
  - aursu/mc hit this once in CI: "write /dev/stdout: broken pipe".
  - It was not reproduced locally in 160 runs (aursu/mc note 18; internals
    article `build-release/version-stamp-pipe.md`).
  - Not hit in this repository so far.
- **The Operator's output needs no change.** Both binaries the step checks,
  `/minio-operator` and `/minio-operator-sidecar`, use `github.com/minio/cli`
  v1.24.2 with its default `VersionPrinter` (`help.go:229-230`). That is one
  `fmt.Fprintf(c.App.Writer, "%v version %v\n", ...)`: one line, one write, with
  no copyright lines after it. aursu/mc and aursu/minio change their output to
  get there.
- **A second line now fails the check** instead of being cut off silently. That is
  intended: the stamp is meant to be exactly one known line.

## Why not the obvious alternatives

- **Capture the whole output and cut the first line in bash**
  (`out=...; version="${out%%$'\n'*}"`). That was proposed first for aursu/mc and
  withdrawn by Alexander: it keeps a multi-line output and hides a change of it.
- **`|| true` or dropping `pipefail`.** That would also hide a failing
  `docker run`.

## Verification

The step runs on every pull request in the release-image workflow. The job of
this pull request checks both images.
