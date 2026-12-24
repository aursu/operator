# 85 - default MinIO image aursu.20

## Problem

The default MinIO image of `v7.1.1-aursu.19`, aursu.19, has holes that aursu.20
closes ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.20.md)):

- one streaming PUT, or an anonymous DeleteObjects, could exhaust a node's
  memory;
- a captured request could be replayed with another body;
- batch expire deleted versions under Object Lock;
- the certificate sign-in mapped a certificate the client did not own;
- a restricted credential could lift its restriction through access keys;
- a PUT or DELETE of a bucket sub-resource could create or delete the bucket.

## Change

The default MinIO image moves to
`ghcr.io/aursu/minio:RELEASE.2026-12-24T09-32-06Z.aursu.20` in the places of
every default image change ([note 11](11-default-images.md)):

- `DefaultMinIOImage` in `pkg/apis/minio.min.io/v2/constants.go`;
- the tenant chart's `values.yaml` (the image and the commented example);
- `docs/tenant-creation.md`;
- `examples/kustomization/base/tenant.yaml`;
- the table in `install.md`;
- `:minio-image:` in both CRD references, regenerated with
  `make regen-crd-docs`, which reads it from `DefaultMinIOImage`
  ([note 84](84-crd-reference-fork-links.md)).

The Kind suite moves with it:

- `TEST_MINIO_TAG`;
- the image the restart and pool tests pin by digest. The image has a single
  platform manifest, `sha256:bc63fc69…`, read from the registry;
- the hotfix update test, which now goes from aursu.19 to aursu.20.

The KES image (`2025-03-12T09-35-18Z.aursu.2`) does not change. The bundled
`mc` is aursu.11, which the Kind suite already uses ([note 83](83-test-mc-aursu11.md)).

`upgrade.md` gets a section "MinIO aursu.20" with the upgrade notes of the
release text that concern a tenant: the requests now refused, restricted
credentials, rolling restarts with notification targets, `aws:groups`, the
Signature V2 switch and console sessions.

The notes that touch the Operator were checked against the code:

- The 503 at startup (aursu/minio #288) applies only while
  `loadingNotifications` is set, which a server without targets clears as soon
  as its targets are discovered. The tenant pod's readiness probe asks
  `/minio/health/live` through the sidecar, which is not held, and the
  restart's next pod is chosen when every pod is Ready and every server sees
  every drive (`serversSeeAllDrives`). So the Operator does not wait for the
  scan, and the section says that two pods can answer 503 at once.
- `CreateBuckets` calls `MakeBucket`, one of the routes held. minio-go
  v7.0.89 retries 503 (`retryableHTTPStatusCodes`, `MaxRetry = 10`), and a
  failure leaves the Tenant in "Provisioning default buckets" until the next
  sync.
- The Operator's STS endpoint issues `AssumeRole` sessions with a session
  policy, so #275 refuses them access key changes. The Operator itself creates
  users and sets policies with the tenant's root credentials.

The release that ships this is `v7.1.1-aursu.20`, a separate PR.

## Why not the obvious alternative

Leaving the default image to the release PR would keep master's default image
and the Kind suite on different MinIO releases until the tag, as note 70 says.
