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
- Installing with Argo CD, and known issues: [`install.md`](install.md).
- Upgrading a cluster from the upstream Operator, or from an earlier release of
  this fork: [`upgrade.md`](upgrade.md).

## Notes

| # | Note |
|---|---|
| 01 | [Tenant env `valueFrom` in config.env](notes/01-sidecar-env-valuefrom.md) |
| 02 | [Release images from source](notes/02-release-images.md) |
| 03 | [Go 1.27.4, vulnerable modules, CI that can pass](notes/03-go-1.27-dependencies.md) |
| 04 | [Kind tests run the fork's MinIO images](notes/04-test-images.md) |
| 05 | [The tests wait for the Operator's rollout, not for its pods](notes/05-operator-rollout-wait.md) |
| 06 | [Kind tests: the runner's inotify limits](notes/06-kind-inotify-limits.md) |
| 07 | [The Kind jobs take the binaries from artifacts, not from the cache](notes/07-binaries-as-artifacts.md) |
| 08 | [config.env is replaced in one step, from the newest state](notes/08-config-env-atomic-write.md) |
| 09 | [A release publishes both images or none](notes/09-release-publish-after-both.md) |
| 10 | [Kind tests run the images a release is built from](notes/10-kind-release-images.md) |
| 11 | [Default images: the fork's own, or ones that are still served](notes/11-default-images.md) |
| 12 | [Tenant health status: never green over a failed check](notes/12-tenant-health-status.md) |
| 13 | [The pod informer receives pod events again](notes/13-pod-informer-watchlist.md) |
| 14 | [No upstream signing key in the tenant's configuration](notes/14-no-upstream-minisign-key.md) |
| 15 | [Health check writes: the healing count, unchanged writes, the validator](notes/15-health-check-writes.md) |
| 16 | [CI: release versions checked against the tag, informers checked in kind tests](notes/16-ci-release-versions-bookmarks.md) |
| 17 | [Upstream documentation points to the fork](notes/17-docs-point-to-the-fork.md) |
| 18 | [The ubi-micro base image digest is served for a week](notes/18-ubi-micro-weekly-digest.md) |
