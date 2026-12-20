# 70 - default MinIO image aursu.19

## Problem

`v7.1.1-aursu.16`'s default MinIO image, aursu.18, has holes that aursu.19
closes ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.19.md)):

- a `Deny` on a policy condition was bypassed by another spelling of the same
  value: Object Lock mode, legal hold, version ID, encryption name, KMS key ARN,
  and OpenID claims named like request values;
- a write marked as a replica replaced, unlocked or deleted a locked version,
  even under COMPLIANCE;
- replicated lock and tag changes stored SSE-KMS data in plain text on the
  target;
- a revoked STS session kept working on every node but the one that revoked it;
- every OpenID session of a user took the policy of the user's latest login;
- replication source headers let any writer date a version in the future;
- Signature V2 in the `Authorization` header accepted unsigned parts;
- a key the OpenID provider removed kept working until a restart;
- tier listings returned an Azure service principal secret.

## Change

The default MinIO image moves to
`ghcr.io/aursu/minio:RELEASE.2026-12-20T17-23-16Z.aursu.19` in the places of
every default image change ([note 11](11-default-images.md)):

- `DefaultMinIOImage` in `pkg/apis/minio.min.io/v2/constants.go`;
- the tenant chart's `values.yaml` (the image and the commented example);
- `docs/tenant-creation.md`;
- `examples/kustomization/base/tenant.yaml`;
- the table in `install.md`.

The Kind suite moves with it:

- `TEST_MINIO_TAG`;
- the image the restart and pool tests pin by digest. The image has a single
  platform manifest, `sha256:36e098bf…`, read from the registry;
- the hotfix update test, which now goes from aursu.18 to aursu.19.

The KES image (`2025-03-12T09-35-18Z.aursu.1`) and the bundled `mc` (aursu.9)
do not change.

`upgrade.md` gets a section "MinIO aursu.19". It covers what the release
changes for a tenant's users and replication:

- OpenID session policies;
- clock skew and the rights of a replication user;
- condition values;
- replica writes;
- revoking STS sessions (`mc admin accesskey sts-revoke`);
- Signature V2 in the header.

It also says why the Operator itself is not affected. The Operator signs with
V4 and sends no replication headers. Its STS endpoint issues `AssumeRole`
sessions, which carry a session policy, not an OpenID policy claim. The new
check in `IsAllowedSTS` (aursu/minio #267, `sessionPolicies`) reads only the
OpenID claim, so it does not apply to them.

The upgrade notes of the release text were checked against the merged code
before they went into `upgrade.md`:

- the 15-minute window is `globalMaxSkewTime` (#260);
- the `username` claim no longer replaces `aws:username` (#264);
- the expiry outside 15 minutes to 365 days is `XMinioAdminInvalidArgument`
  (#265);
- the session's own policies come from `sessionPolicies` (#267).

The release that ships this is `v7.1.1-aursu.17`, a separate PR. `.16` is
already the CRD reference release (note 69).

## Why not the obvious alternative

Leaving the default image to the release PR, as `.15` did, would keep master's
default image and the Kind suite on different MinIO releases until the tag. The
suite should run on the image the next release ships, so both move here, and
the release PR names only the Operator version.

## Correction (2026-12-20)

The first version of the "MinIO aursu.19" section named the command
`mc admin user revoke-tokens`, as the aursu.19 release text does. mc has no
such command: mc aursu.9 answers "`revoke-tokens` is not a recognized
command". `revoke-tokens` is the admin API (`/minio/admin/v3/revoke-tokens`).
The mc commands that call it are `mc admin accesskey sts-revoke` and
`mc idp ldap accesskey sts-revoke`. The section now names those.
