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

## Releasing

A release `v7.1.1-aursu.<N>` is a pull request, then a tag; the tag starts
"Release images" (`.github/workflows/release-image.yml`).

1. **Release pull request** (`release/v7.1.1-aursu.<N>`): the new version in
   `helm/operator/Chart.yaml` and `helm/tenant/Chart.yaml` (`version`,
   `appVersion`), `helm/operator/values.yaml` (`tag`) and
   `resources/base/deployment.yaml` (`image`), and the release named in
   [`install.md`](install.md). With a new server release, also the default
   MinIO image: `pkg/apis/minio.min.io/v2/constants.go`,
   `helm/tenant/values.yaml` and the tenant example (note 11). And the text
   of the GitHub Release, `fork/releases/v7.1.1-aursu.<N>.md`
   ([`releases/README.md`](releases/README.md), note 64): without it the tag
   publishes nothing.
2. **Base images, re-pinned in the same pull request:** the `9-ubi-micro`
   pin in `Dockerfile.release` set to the digest the tag names now
   (`docker buildx imagetools inspect quay.io/rockylinux/rockylinux:9-ubi-micro`).
   Rocky rebuilds that tag on Sundays at about 08:30 UTC and quay drops the
   old digest (note 18), so tag on the day of the re-pin: a tag pushed after
   a Sunday rebuild with the old pin fails to build. Every other pinned
   digest must resolve in its registry, not only from a local cache.
   The images the CI would take from Docker Hub (`golang`, buildkit, binfmt,
   the Kind nodes) come from `ghcr.io/aursu/mirror`: a new version goes into
   `.github/mirror-images.txt` and the mirror first (note 67).
3. **Tag** the merge commit, annotated (`git tag -a v7.1.1-aursu.<N>`). The
   step "Versions in the charts and manifests" fails the run when a file of
   step 1 names another release (note 16).
4. **After the tag:** "Release images" is green; both images are published
   or neither (note 09). The digest of each image in the registry is the one
   the run printed at push. The run then creates the GitHub Release, marked
   latest (note 64).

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
| 19 | [Pod disruption budgets for the tenant's pools](notes/19-pool-disruption-budgets.md) |
| 20 | [A pool's StatefulSet is re-created for podManagementPolicy, without a MinIO restart](notes/20-pool-statefulset-recreate.md) |
| 21 | [The sidecar's readiness probe starts at once](notes/21-sidecar-readiness-no-delay.md) |
| 22 | [The Operator restarts the servers (design, issue #31)](notes/22-operator-driven-restarts.md) |
| 23 | [No in-place update attempt for an image without update artifacts](notes/23-skip-inplace-without-signature.md) |
| 24 | [Restart building blocks: classification, revisions, preconditions, expectations](notes/24-restart-building-blocks.md) |
| 25 | [The Operator restarts the pool pods, by class](notes/25-operator-restarts-by-class.md) |
| 26 | [Rendered configuration building blocks: sources, render, decision](notes/26-rendered-configuration-building-blocks.md) |
| 27 | [The servers run the rendered configuration; Secret changes on confirmation](notes/27-rendered-configuration-applied.md) |
| 28 | [Fixes after a review of the restarts and the rendered configuration](notes/28-restarts-review-fixes.md) |
| 29 | [Review fixes, second part: a deleted configuration Secret, the restart target in statefulset mode](notes/29-review-fixes-second.md) |
| 30 | [Fixes after a second review: pool removal, a broken pod, the sources snapshot, an empty root password](notes/30-review-02-fixes.md) |
| 31 | [In-place image patch building blocks](notes/31-in-place-patch-building-blocks.md) |
| 32 | [The Operator patches images in place: a new MinIO image, an Operator upgrade](notes/32-in-place-image-patch.md) |
| 33 | [MinIO's in-place update removed, with the Operator's update server](notes/33-remove-inplace-update.md) |
| 34 | [The release workflow reads `--version` without a pipe](notes/34-version-stamp-no-pipe.md) |
| 35 | [Lowering the pods' resources under a full quota is not refused](notes/35-restart-quota-lower-requests.md) |
| 36 | [An optional reference made required applies at once; a clearer "not found"](notes/36-config-required-reference.md) |
| 37 | [go.mod tidied](notes/37-go-mod-tidy.md) |
| 38 | [A pool taken out before it was initialized; a quota refusal for a pool short of replicas](notes/38-pool-removal-and-quota-review-03.md) |
| 39 | [The gates of a restart: no template write past a blocker, no stale revision, drives after a fallback](notes/39-restart-gates-review-03.md) |
| 40 | [One round of in-place patches: a conflict does not end it; truthful events](notes/40-inplace-round-review-03.md) |
| 41 | [The restart status is written before its event, and survives conflicts](notes/41-restart-status-write.md) |
| 42 | [Pre-pull pods go when the pre-pull ends; each node's pool; the opt-out clears the restart](notes/42-prepull-cleanup.md) |
| 43 | [The sources of the applied configuration survive a failed status write](notes/43-config-sources-window.md) |
| 44 | [Fewer API calls per sync: the Secret cache, no unused reads, no dry run for nothing](notes/44-api-savings-a.md) |
| 45 | [The ControllerRevisions from a cache, the dry run reused while nothing changed](notes/45-api-savings-b.md) |
| 46 | [The credentials of a rendered Secret are read once](notes/46-credentials-cache.md) |
| 47 | [One writer for the tenant status: a pool change no longer lost on a conflict](notes/47-status-writer.md) |
| 48 | [syncHandler split by restart mode, and how the split was shown to change nothing](notes/48-sync-by-restart-mode.md) |
| 49 | [pre-pull pods exist only while the status says PrePulling](notes/49-prepull-sweep.md) |
| 50 | [the sources of a replaced configuration go once the status names the new one](notes/50-config-sources-prune.md) |
| 51 | [the restart phase says Applying when the restart is applied](notes/51-restart-phase-applying.md) |
| 52 | [a terminal pod is not a replica in place for the quota](notes/52-quota-terminal-pods.md) |
| 53 | [the dry-run cache drops entries past the ttl](notes/53-dryrun-cache-ttl.md) |
| 54 | [the new MinIO binary checks the new configuration before every server restarts](notes/54-config-check-pod.md) |
| 55 | [Go 1.27.5 and x/net 0.64.0](notes/55-go-1.27.5.md) |
| 56 | [default MinIO image aursu.15, and the check after minio#211](notes/56-default-minio-aursu15.md) |
| 57 | [default MinIO image aursu.16](notes/57-default-minio-aursu16.md) |
| 58 | [a re-created StatefulSet's pods are adopted before the restart is decided](notes/58-recreated-statefulset-adoption.md) |
| 59 | [release v7.1.1-aursu.12: the #74 fix alone](notes/59-release-12.md) |
| 60 | [`podManagementPolicy` in an edit of its own](notes/60-policy-edit-of-its-own.md) |
| 61 | [a re-created StatefulSet keeps the template its pods run](notes/61-recreated-statefulset-keeps-pod-template.md) |
| 62 | [the pods of an all-at-once restart are deleted concurrently](notes/62-restart-pods-deleted-concurrently.md) |
| 63 | [release v7.1.1-aursu.13: the re-created StatefulSet's template, concurrent deletes](notes/63-release-13.md) |
| 64 | [GitHub Releases for the release tags](notes/64-github-releases.md) |
| 65 | [default MinIO image aursu.17](notes/65-default-minio-aursu17.md) |
| 66 | [default MinIO image aursu.18, default KES image from the KES fork](notes/66-default-minio-aursu18-kes-fork.md) |
| 67 | [the CI pulls its Docker Hub images from a ghcr mirror](notes/67-ghcr-mirror.md) |
| 68 | [weekly cleanup of the untagged package versions](notes/68-ghcr-cleanup.md) |
| 69 | [the CRD reference with status, generated and checked in CI](notes/69-crd-reference-status.md) |
| 70 | [default MinIO image aursu.19](notes/70-default-minio-aursu19.md) |
| 71 | [the Operator's own documents checked against the code](notes/71-docs-audit.md) |
| 72 | [SFTP needs TLS: the Operator refuses the combination](notes/72-sftp-needs-tls.md) |
| 73 | [the StatefulSet restart mode is gone](notes/73-remove-statefulset-restart-mode.md) |
| 74 | [charts, manifest and API comments: the findings of the docs audits](notes/74-chart-and-comment-cleanup.md) |
| 75 | [default KES image aursu.2](notes/75-default-kes-aursu2.md) |
| 76 | [CRD reference: a stray quote in `pools.securityContext`](notes/76-crd-doc-quote.md) |
| 77 | [one Tenant can no longer stop the Operator](notes/77-tenant-panics.md) |
| 78 | [`status.waitingOnReady` no longer turns off certificate checks](notes/78-waiting-on-ready.md) |
| 79 | [a second Tenant in a namespace no longer stops the first](notes/79-second-tenant-in-namespace.md) |
| 80 | [SFTP without TLS: a host key mounted through `additionalVolumes` is accepted](notes/80-sftp-host-key-volume.md) |
| 81 | [the upgrade of a StatefulSet-mode Tenant: a test and the guide](notes/81-upgrade-from-statefulset-mode.md) |
| 82 | [CRD manifests regenerated, and checked in CI](notes/82-crd-manifests.md) |
| 83 | [Kind suite on mc aursu.11](notes/83-test-mc-aursu11.md) |
| 84 | [CRD reference: the fork's links and default images at the source](notes/84-crd-reference-fork-links.md) |
| 85 | [default MinIO image aursu.20](notes/85-default-minio-aursu20.md) |
| 86 | [`--hosts-template` removed](notes/86-remove-hosts-template.md) |
| 87 | [the sidecar exits 0 on SIGTERM](notes/87-sidecar-sigterm-exit.md) |
| 88 | [default MinIO image aursu.21](notes/88-default-minio-aursu21.md) |
