# Security Policy

## Supported Versions

Security and dependency updates for this fork are provided on the `master` branch and in the
newest release tag `v7.1.1-aursu.<N>` ([tags](https://github.com/aursu/operator/tags)), with
the images `ghcr.io/aursu/minio/operator` and `ghcr.io/aursu/minio/operator-sidecar`.
When a security update is published, upgrade to the newest release
([fork/upgrade.md](fork/upgrade.md)).

The upstream MinIO Operator (`minio/operator`) is archived; its security contacts do not
handle this fork.

## Reporting a Vulnerability

Please report security issues affecting [aursu/operator](https://github.com/aursu/operator)
privately rather than opening a public GitHub issue:

- By email: **alexander.ursu@gmail.com**
- Or via [GitHub Security Advisories](https://github.com/aursu/operator/security)

Issues in the MinIO server, `mc` or the console belong to
[aursu/minio](https://github.com/aursu/minio/blob/master/SECURITY.md).

Please include a detailed explanation of the issue:

- Affected component (operator, sidecar / init container, Helm chart, CRD) or Go module
- Vulnerability class (DoS, authentication bypass, information disclosure, etc.)
- Assumptions, preconditions, and reproduction steps or proof-of-concept

## Handling Process

Vulnerability reports are handled on a best-effort maintainer basis:

1. Acknowledge the report and verify reproduction steps and impact.
2. Audit related code paths to check for similar issues.
3. Prepare a fix (with a regression test when applicable) targeting `aursu/operator:master`.
4. Publish a new release tag and a note under [fork/notes/](fork/notes/).

Please indicate in your report whether you would like to be credited; by default reporter
details are kept private.
