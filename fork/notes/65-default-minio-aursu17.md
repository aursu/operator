# 65 - default MinIO image aursu.17

## Problem

`v7.1.1-aursu.13`'s default MinIO image, aursu.16, lets the holder of a
presigned upload URL copy any object its signer can read (CVE-2026-97731,
CVE-2026-122267; aursu/minio #242, [release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.17.md)).
A Signature V4 request is valid only for the headers its signature lists, but
the server checked that only for `x-amz-meta-*` on presigned URLs. A `PUT`
with an unsigned `x-amz-copy-source` became a CopyObject, authorized with the
signer's credentials. A request signed in its `Authorization` header and
captured once could be replayed the same way. aursu.17 is aursu.16 with that
fix, the bundled mc aursu.9 and the console that names it.

## Change

`v7.1.1-aursu.14` is `.13`'s code with `DefaultMinIOImage`
`ghcr.io/aursu/minio:RELEASE.2026-12-17T22-36-52Z.aursu.17`
(`sha256:29f4b4238cab82c2b4be955730bc31848382da53dd41c79faa3bcef740214830`),
in the same places as every default image change ([note
11](11-default-images.md)). `upgrade.md` has "From `.13` to `.14`" and "MinIO
aursu.17". The Kind suite runs aursu.17:

- `TEST_MINIO_TAG`;
- the `same_image` digests of `operator-restarts.sh` and `pool-recreate.sh`;
- `tenant-hotfix-update`, aursu.16 → aursu.17.

The tests' mc moves to aursu.9, the mc that aursu.17 bundles (`TEST_MC_RELEASE`,
and the sha256 of `mc-linux-amd64` from that release's `.sha256sum`). No new
test case: the Operator's code does not change.

## What aursu.17 asks of the Operator, and why the code does not change

- **Its own requests.** aursu.17 refuses a request with an `x-amz-*` header that
  the signature does not cover. The Operator reaches the tenant through
  minio-go v7.0.89 and madmin-go v3.0.100, which sign every `x-amz-*` header
  they send. No Operator code sets an `x-amz-*` request header itself: the only
  one it names, `x-amz-request-id` (`pkg/controller/sts.go`), is a response
  header of its own STS endpoint. The Kind suite exercises every Operator path
  to the tenant against aursu.17.
- **Proxies in front of a tenant** that add `x-amz-*` headers after signing
  (CloudFront's `X-Amz-Cf-Id`) now get 400. The Operator does not create such
  a proxy; `upgrade.md` tells the tenant's owner to strip the header there.

## Why not the obvious alternatives

- **Keep aursu.16 as the default and only document aursu.17.** A Tenant without
  `spec.image` would keep a server through which presigned upload URLs copy
  other objects; every earlier default change followed the server's security
  release for that reason.
- **Leave the tests' mc at aursu.8.** The tests stand for what a tenant runs,
  and aursu.17 bundles aursu.9. aursu.9 differs from aursu.8 only in accepting
  `s3:ForceDeleteObject` in access key policies.
