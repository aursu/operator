# 83 — Kind suite on mc aursu.11

Date: 2026-12-24.

The Kind suite ran `mc` aursu.9 (`testing/common.sh`, `TEST_MC_RELEASE`), from
2026-12-15. aursu/mc has since released aursu.10 and aursu.11
(`RELEASE.2026-12-23T23-53-53Z.aursu.11`), the release that goes with the
MinIO server aursu.20.

## Change

- `TEST_MC_RELEASE` names aursu.11; the suite takes the binary from that
  release and the `ghcr.io/aursu/mc` image of the same tag.
- `TEST_MC_LINUX_AMD64_SHA256` is the release's `mc-linux-amd64.sha256sum`
  (`119816244ebc…`), which equals the digest GitHub lists for the asset.

## Checked

The image tag exists on ghcr.io. The Kind jobs of this PR run the suite on it;
nothing else in the repository pins an `mc` release.
