# 56 - default MinIO image aursu.15, and the check after minio#211

## Problem

`v7.1.1-aursu.9`'s default MinIO image, aursu.14, has security holes that
aursu.15 closes: policy wildcards with exponential matching cost, and
credentials or configuration values in `mc admin trace`, server info,
`mc batch describe` and the index of an encrypted zip archive
([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.15.md)).

aursu.14's `--check-config` also called four kinds of configuration valid that
a start refuses (minio#211): a parity that does not fit every pool, port 0 or
an `https://`/certificate mismatch in a multi-server layout, KES and MinIO KMS
settings that cannot be loaded, `--ftp`/`--sftp` options a start refuses. The
Operator's check ([note 54](54-config-check-pod.md)) let such a change through,
and the servers it restarted at once did not start.

## Change

`v7.1.1-aursu.10` is `.9`'s code with `DefaultMinIOImage`
`ghcr.io/aursu/minio:RELEASE.2026-12-12T17-34-29Z.aursu.15`
(`sha256:9cf16d9d5022427ee51e661e347502a9c21cd40bbab0b9efb38edea974637da3`),
in the same places as every default image change ([note
11](11-default-images.md)). `install.md` says what the check catches from
aursu.15 and where it cannot see a file; `upgrade.md` has "From `.9` to `.10`"
and "MinIO aursu.15".

The Kind suite runs aursu.15 (`TEST_MINIO_TAG`, the `same_image` digests,
`tenant-hotfix-update` aursu.14 → aursu.15), plus two cases:

- `operator-configuration.sh`: KES settings whose client certificate does not
  exist. aursu.15's check answers exit 2, the finding with no subsystem and
  every `MINIO_KMS_KES_*` variable that is set; the restart ends `Failed`,
  no pod is replaced, and taking the settings back restarts nothing. aursu.14
  answers `valid` for the same environment (both run on the build host before
  the test was written). The endpoint is `kes.example.invalid`: the check
  loads the certificate before it would connect, and an unreachable but
  well-formed KES stays valid (minio's own test of #211 has both cases).
- `console-tenant+kes.sh`: a valid change of the KES tenant
  (`MINIO_API_REQUESTS_MAX`) reaches `Done`, checked.

## Why the check pod does not change

From aursu.15 the check reads the files a start reads: the SFTP host key, the
FTP certificate and key, the KES client certificate, key and CA. Run without
them, it refuses a valid configuration.

`configCheckPod` deep-copies the pool's pod template: every volume, mount,
environment variable and init container. The SFTP host key is the tenant's
TLS private key in the certificates volume (`--sftp ssh-private-key=` under
`MinIOCertPath`); the KES client certificate and CA are template volumes; FTP
options come only from the tenant's own arguments or environment, and their
files from its volumes. So the check pod has every file the servers have. The
KES job's new case fails if that stops being true.

The one difference is the drives: the volume claim templates become empty
directories, because the check only parses their paths and a check must not
mount a server's data volume. A key or certificate kept on a drive is missing
in the check pod. No Tenant field puts one there; `install.md` and
`upgrade.md` say to keep such files in a Secret.

## Why not the obvious alternatives

- **Mount the drives in the check pod.** A `ReadWriteOnce` volume is held by
  the running server; the check would wait for it or need the server stopped,
  which is what the check exists to avoid.
- **Skip the check when a tenant names files.** That would let through again
  the KMS and FTP cases minio#211 added.
