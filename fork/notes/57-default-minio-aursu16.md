# 57 - default MinIO image aursu.16

## Problem

`v7.1.1-aursu.10`'s default MinIO image, aursu.15, has holes and data-loss
bugs that aursu.16 fixes ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.16.md)).
Among them:

- the internode token written to audit records (#216);
- force-delete checked only `s3:DeleteObject` (#217);
- an overwrite placed in another pool (#219);
- key rotation that rewrote versions (#220) or, from the generated template,
  rotated every object (#238);
- lifecycle and batch expiry that removed nested keys or a version written
  meanwhile;
- decommission and rebalance that lost versions;
- `partNumber` reads that returned another part;
- a missing or empty root credential file that started the server with
  `minioadmin` (#240).

## Change

`v7.1.1-aursu.11` is `.10`'s code with `DefaultMinIOImage`
`ghcr.io/aursu/minio:RELEASE.2026-12-14T23-54-00Z.aursu.16`
(`sha256:82d95b33f8261f73e9e774e25b3d95c80612a3f00a1c8063832436d7cfbdfe7d`),
in the same places as every default image change ([note
11](11-default-images.md)). `upgrade.md` has "From `.10` to `.11`" and
"MinIO aursu.16". The Kind suite runs aursu.16 (`TEST_MINIO_TAG`, the
`same_image` digests, `tenant-hotfix-update` aursu.15 → aursu.16); mc stays
aursu.8, the mc bundled with aursu.16. No new test case: no Operator code
changes.

## What aursu.16 asks of the Operator, and why the code does not change

- **A drained pool: the servers restart without it before it goes away.**
  Until they do, lifecycle "expire all versions" and batch expiry wait for the
  drained pool's lock and fail. With Operator-driven restarts (the default)
  `removePools` deletes a removed pool's StatefulSet only once every
  remaining server runs the configuration without it ([note
  30](30-review-02-fixes.md)): the order aursu.16 needs. With
  `v1.min.io/restarts: statefulset`, `checkForPoolDecommission` asks the
  servers to restart and deletes the StatefulSet at once; `upgrade.md` says
  to check the restart before relying on expiry.
- **Every server on aursu.16 before a drain.** The Operator patches a new
  image into every pod of a tenant at once ([note 32](32-in-place-image-patch.md)),
  so a tenant does not run two releases for long; `upgrade.md` says to wait
  until all pods run it.
- **Root credential files** (#240). The release image names
  `/run/secrets/access_key` and `secret_key` by default, and aursu.16 refuses
  the default credentials while a named file is missing. A tenant's pods have
  no such files, but the Operator refuses a tenant without a root user and
  password (`ErrNoRootCredentials`, `pkg/configuration/rendered.go:181`) and
  passes them in `config.env`, so the server never falls back to the default
  credentials and the missing files are not an error.
- **Root password after audit logging** (#216), **`s3:ForceDeleteObject`**
  (#217), **507 on a full pool** (#219): changes for the tenant's owner,
  in `upgrade.md`.

## Why not the obvious alternatives

- **Make the `statefulset` restart mode wait before deleting a removed pool.**
  That mode keeps upstream's behaviour on purpose for tenants that opt out of
  Operator-driven restarts (note 25); changing it is a code change for a
  rare path, so this release documents the check instead.
- **Mount empty credential files in tenant pods.** An empty file now stops the
  server; the files are not needed because the credentials come through
  `config.env`.
