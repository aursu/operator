# 80 — SFTP without TLS: a host key mounted through `additionalVolumes` is accepted

Date: 2026-12-24. Review 19, finding F3. Alexander decided to allow it.

#93 (note 72) refused `features.enableSFTP: true` on a Tenant without TLS,
on the premise that such a Tenant never ran: the SFTP server's host key is
`/tmp/certs/private.key`, which is the TLS private key, and without TLS
nothing is mounted there. The premise misses one layout: a Tenant without TLS
(TLS ended at an ingress or a mesh) that mounts the key there itself through
`additionalVolumes` and `additionalVolumeMounts`. MinIO then finds
`private.key` and no `public.crt`, serves HTTP without TLS, and SFTP listens.
The review ran MinIO aursu.19 with the Operator's arguments both ways: with the
key it starts ("SFTP Server listening on :8022"), without it it exits as note
72 says. Up to `.17` such a Tenant ran; `.18` and `.19` refuse it and stop
managing it.

## What changed

- `validateSFTP` accepts a Tenant without TLS when `mountsSFTPHostKey`: one of
  its `additionalVolumeMounts` is at `/tmp/certs` or at
  `/tmp/certs/private.key` (the path cleaned, so a trailing slash counts), and
  there are as many `additionalVolumes` as mounts. `NewPool` adds the
  additional volumes and mounts only when their counts are equal; with other
  counts nothing would be mounted, so the Tenant is still refused.
- The refusal message names the third way: "…; set requestAutoCert or
  externalCertSecret, or mount the host key at /tmp/certs/private.key through
  additionalVolumes".
- The `enableSFTP` comment in `types.go` (and the regenerated
  `docs/tenant_crd.adoc`), the tenant chart's comment and the `.17` → `.18`
  passage of `fork/upgrade.md` say the same.

## Tests

- `TestTenant_ValidateSFTPHostKeyVolume`: no volume, a mount at the directory
  (with and without a trailing slash) and at the key's path, a mount elsewhere,
  and unequal counts. On `master` the three accepted cases are refused.
- `TestNewPool_SFTPHostKeyFromAdditionalVolume`: such a Tenant passes
  `Validate`, and its MinIO container has the `--sftp
  ssh-private-key=/tmp/certs/private.key` argument and the Tenant's volume at
  `/tmp/certs`. On `master` `Validate` refuses it.

`go test ./pkg/...` passes; golangci-lint: 0 issues.

## Why not check the Secret's content

`Validate` has no client; it cannot read the Secret, and a key missing from
it shows the same way as without the Operator: MinIO exits at start with
"private key file is not accessible". The check stops the case the Operator
can see, a Tenant that mounts nothing there.

## Why only these two paths

They are where MinIO reads the key (`--certs-dir /tmp/certs`,
`ssh-private-key=/tmp/certs/private.key`). A mount at a parent such as `/tmp`
would hide the rest of `/tmp` and is not a layout anyone ran.
