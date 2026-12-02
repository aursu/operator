# aursu/operator

A maintained fork of [minio/operator](https://github.com/minio/operator), which
was archived upstream after commit `34dc398` (2025-10-09; last release
`v7.1.1`). It is the Operator for the server fork
[aursu/minio](https://github.com/aursu/minio).

- Base: upstream `master` `34dc398`.
- Versions: `<upstream version>-aursu.<N>`, the first is `v7.1.1-aursu.1`.
- Images: `ghcr.io/aursu/minio/operator` and `ghcr.io/aursu/minio/operator-sidecar`.
- Changes go into `master` by pull request; each one has a note in
  [`notes/`](notes/) that says what was wrong, what changed and how it was
  tested.

## Notes

| # | Note |
|---|---|
| 01 | [Tenant env `valueFrom` in config.env](notes/01-sidecar-env-valuefrom.md) |
