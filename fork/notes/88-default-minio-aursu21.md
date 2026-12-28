# 88 - default MinIO image aursu.21

## Problem

The default MinIO image of `v7.1.1-aursu.21`, aursu.20, has defects that aursu.21
fixes ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.21.md)):

- uploads through FTP and SFTP to a replicated bucket never reached the target;
- a node whose new pool has more drives than its older pools together lost every
  bucket made before the expansion;
- a tier on the deployment itself stopped every upload until a restart;
- one full drive refused every write to its set;
- a force delete without write quorum answered success;
- anonymous requests naming buckets that do not exist could fill a node's memory.

## Change

The default MinIO image moves to
`ghcr.io/aursu/minio:RELEASE.2026-12-27T10-15-53Z.aursu.21` in the places of
[note 85](85-default-minio-aursu20.md):

- `DefaultMinIOImage` in `pkg/apis/minio.min.io/v2/constants.go`;
- the tenant chart's `values.yaml` (the image and the commented example);
- `docs/tenant-creation.md`;
- `examples/kustomization/base/tenant.yaml`;
- the table in `install.md`;
- `:minio-image:` in both CRD references. `make regen-crd-docs` reads it from
  `DefaultMinIOImage` ([note 84](84-crd-reference-fork-links.md)); with no other
  change to the API types, its output differs from master only in that line,
  which is what the commit changes.

The Kind suite moves with it:

- `TEST_MINIO_TAG`;
- the image the restart and pool tests pin by digest. The image has a single
  platform manifest, `sha256:284c68c9…`, read from the registry;
- the hotfix update test, which now goes from aursu.20 to aursu.21.

The KES image (`2025-03-12T09-35-18Z.aursu.2`) and the bundled `mc` (aursu.11) do
not change.

`upgrade.md` gets a section "MinIO aursu.21" with the release's changes and
upgrade notes that concern a tenant: O_DIRECT, the answers that change (force
delete, bucket delete, DeleteObjects, tiers), full drives, what earlier releases
left behind, FTP with LDAP, the start warnings, console sessions and the coming
Signature V2 default.

The notes that could touch the Operator were checked against the code: the
Operator and the Kind suite delete no objects or buckets in a tenant, add no
tiers, and set none of `MINIO_API_ODIRECT` or the settings now named at start
(`testing/operator-configuration.sh` sets `MINIO_SCANNER_SPEED`, which keeps its
effect). The Operator signs with Signature V4.

The release that ships this is `v7.1.1-aursu.22`, a separate PR.

## Why not the obvious alternative

Leaving the default image to the release PR would keep master's default image and
the Kind suite on different MinIO releases until the tag, as note 85 says.
