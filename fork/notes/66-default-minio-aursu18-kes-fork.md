# 66 - default MinIO image aursu.18, default KES image from the KES fork

## Problem

`v7.1.1-aursu.14`'s default MinIO image, aursu.17, has holes that aursu.18 closes
(CVE-2026-55801, CVE-2026-113466, CVE-2026-150417, and fixes without a CVE
record; [release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.18.md)):

- any user could act as root through a presigned Signature V2 URL: the server
  checked the signature with the last `AWSAccessKeyId` in the query and took the
  identity from the first;
- a fan-out upload wrote past a `Deny` on `s3:PutObject`;
- Console session cookies and SSO state could be forged;
- server self-update could install a binary that was not meant for it;
- a token signed with the root secret whose subject is the root access key opened
  internode RPC;
- Object Lock could be bypassed;
- unsigned or repeated headers changed what a request does.

The default KES image was upstream's last release from quay.io,
`quay.io/minio/kes:2025-03-12T09-35-18Z`. It is built with Go 1.24.1 and modules
with 13 known vulnerabilities that KES code reaches. aursu/minio-kes now
publishes that release rebuilt: `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.1`
([release](https://github.com/aursu/minio-kes/releases/tag/2025-03-12T09-35-18Z.aursu.1)).

## Change

`v7.1.1-aursu.15` is `.14`'s code with two new default images, in the same places
as every default image change ([note 11](11-default-images.md)):

- `DefaultMinIOImage` `ghcr.io/aursu/minio:RELEASE.2026-12-18T14-49-06Z.aursu.18`
  (`sha256:305c5b5f8905aad097b13cf3abe8246d1dba37a2770707ee18aae63045d76355`),
  and the Helm `tenant.image`;
- `DefaultKESImage` `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.1`
  (`sha256:ca69e839fe123ce68788b1b4ac4878d02afbf9b929462a3b9e1c12009b5d0c9d`),
  with these also naming it:
  - the tenant chart's commented KES example;
  - the KES Kustomize examples (`tenant-kes-encryption`, `-gcp`,
    `tenant-certmanager-kes`; the last named `docker.io/minio/kes`, which is
    denied);
  - the Kind KES test;
  - `install.md`.

`upgrade.md` has "From `.14` to `.15`" and "MinIO aursu.18". The Kind suite runs
aursu.18:

- `TEST_MINIO_TAG`;
- the `same_image` digests of `operator-restarts.sh` and `pool-recreate.sh`;
- `tenant-hotfix-update`, aursu.17 → aursu.18.

The tests' mc stays aursu.9, the mc that aursu.18 bundles.

## What aursu.18 asks of the Operator, and why the code does not change

- **Its own requests.** aursu.18 refuses an unsigned `x-minio-*` header, a
  repeated `x-amz-*` or `x-minio-*` header in a signed request, and presigned V2
  parameters that V2 does not sign. The Operator reaches the tenant through
  minio-go and madmin-go with Signature V4 and sets no `x-minio-*` request header
  itself (`pkg`, `cmd`, `sidecar`). The Kind suite exercises its paths against
  aursu.18.
- **The Prometheus bearer token.** With `spec.prometheusOperator` the Operator
  writes a token into `minio-prom-additional-scrape-config` (`GenBearerToken`):
  HS512 with the root secret, `sub` the root access key, `iss` `prometheus`.
  aursu.18 still accepts it on the metrics endpoints (`metricsRequestAuthenticate`
  and the issuer check of `AuthMiddleware`), and no longer on internode RPC (a
  node token only). Metrics keep working. Whoever could read that Secret could
  reach internode RPC on aursu.17 and earlier: `upgrade.md` says when to change
  the root password. The Operator re-signs the token when the secret changes:
  `checkAndCreatePrometheusAddlConfig` rewrites a token that does not verify.
- **Console sessions** are the server's own; the all-at-once image change keeps
  the overlap of old and new servers to the restart.
- **Self-update.** The Operator changes images; it never runs `mc admin update`.

## KES image tag and `--auth=off`

The Operator adds `--auth=off` to the KES arguments when it can tell the KES
config version from the image tag (`getKesConfigVersion`). A tag
`2025-03-12T09-35-18Z.aursu.1` does not parse (`ReleaseTagToReleaseTime` reads
the field after the first dot), so the KES pods of the new default start without
it. KES 2025-03-12T09-35-18Z ignores the flag anyway: it only prints
`'--auth' flag is deprecated and no longer honored`, and takes client
certificate verification from its configuration file (the Tenant's
`spec.kes.kesSecret`), with the flag or without it. The parser stays as it is.

## Why not the obvious alternatives

- **Keep aursu.17 as the default and only document aursu.18.** A Tenant without
  `spec.image` would keep a server on which any user can act as root through a
  presigned V2 URL.
- **Keep upstream's KES image.** It is the same release with known vulnerable
  modules; the fork's build is a drop-in replacement (same layout, entrypoint and
  port). Only `spec.kes.image` changes.
- **Teach `getKesConfigVersion` the `.aursu.N` suffix**, so that the flag stays.
  That would change shipped code to keep passing a flag that the KES this tag
  names ignores. It raises neither security nor performance.
- **Move the KES pods all at once, like the MinIO servers.** The Operator rolls
  the KES StatefulSet as before. KES is stateless, and with two replicas (the
  default) one serves while the other is replaced.
