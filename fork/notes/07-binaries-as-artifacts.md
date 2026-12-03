# 07 - The Kind jobs take the binaries from artifacts, not from the cache

## Problem

The `operator` and `sidecar` jobs build the binaries and the Kind jobs
build the test images from them. They were passed on through the Actions
cache (`actions/cache/save@v3`, key `<os>-binary-<run id>`, restored by
`actions/cache@v3`).

On #5 (2026-12-03) the `sidecar` job logged
`Cache saved with key: Linux-sidecar-binary-47079712227`; in the same run
six of the eight Kind jobs then logged `Cache not found for input keys:
Linux-sidecar-binary-47079712227` and failed in `docker build`
(`"/minio-operator-sidecar": not found`), while the other two found it.
The cache is meant for reuse across runs and may miss; a missed restore
is not an error for `actions/cache`, so the job ran on without the file.

## Change

- The binaries are artifacts (`actions/upload-artifact` v7.0.2,
  `operator-binary` and `sidecar-binary`, kept one day,
  `if-no-files-found: error`); every Kind job downloads them
  (`actions/download-artifact` v8.0.2). A missing artifact fails the
  download step itself, with its name.
- Artifacts do not keep file modes, and both Dockerfiles run the binary
  as the entrypoint without a `chmod`: a step sets `0755` after the
  download.
- Both actions are pinned by commit, as in the release workflow.

The commented-out KES job keeps its old cache steps; it is not run.

## Tests

- actionlint v1.7.7: no new finding (the only ones left are the old
  `actions/checkout@v3` runtime warnings).
- The Kind jobs on this pull request use the artifacts.
