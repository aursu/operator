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
**Correction (2026-12-03, same day):** the first version of this note
blamed the cache service. The cause is the jobs' `needs`: every Kind job
uses the sidecar binary, but only `test-tenant` listed `sidecar` in
`needs`; the other seven waited for `operator` only and could start
before `sidecar` had saved its binary. That is why `test-tenant` never
missed and the others missed now and then. The same race showed with
artifacts on #5 (`Artifact not found for name: sidecar-binary`, ten
seconds into `test-tenant-hotfix-update`).

A missed restore is not an error for `actions/cache`, so a job ran on
without the file and failed later in `docker build`.

## Change

- Every Kind job needs `operator` **and** `sidecar` (seven had `operator`
  only). This is the fix. (2026-12-05: superseded by note 10 — one `images`
  job builds both release images and every Kind job loads them.)
- The binaries are passed as artifacts, which are meant for files
  between the jobs of one run (the cache is for reuse across runs):
  `actions/upload-artifact` v7.0.2 (`operator-binary`, `sidecar-binary`,
  kept one day, `if-no-files-found: error`), and every Kind job downloads
  them with `actions/download-artifact` v8.0.2. A missing artifact fails
  the download step itself, by name, instead of a later `docker build`.
- Artifacts do not keep file modes, and both Dockerfiles run the binary
  as the entrypoint without a `chmod`: a step sets `0755` after the
  download.
- Both actions are pinned by commit, as in the release workflow.

The commented-out KES job keeps its old cache steps; it is not run.

## Tests

- actionlint v1.7.7: no new finding (the only ones left are the old
  `actions/checkout@v3` runtime warnings).
- The Kind jobs on this pull request use the artifacts.
