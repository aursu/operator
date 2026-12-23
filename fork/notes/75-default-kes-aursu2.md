# 75 — Default KES image aursu.2

## Problem

The default KES image, `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.1`
([note 66](66-default-minio-aursu18-kes-fork.md)), has defects that the KES
fork's next release fixes
([release](https://github.com/aursu/minio-kes/releases/tag/2025-03-12T09-35-18Z.aursu.2)):

- `keys:` in the configuration created no keys;
- the log streams `/v1/log/audit` and `/v1/log/error` delivered nothing;
- self describe answered `404` to every identity but the admin;
- without `cache.expiry.unused`, `any` was set to 30 seconds and unused keys
  were never evicted;
- a policy rule with `*` before its end matched nothing, so such a `deny`
  denied nothing.

## Change

`DefaultKESImage` is `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.2`
(`sha256:2216b33dab71b803ee61a84d3739e2b2b05d35f7f243bcc27b282e4d19c7c444`),
and the places that name the default with it, as in note 66:

- `docs/kes.md`, `fork/install.md`, the general KES lines of
  `fork/upgrade.md` (the history of `.15` keeps aursu.1);
- the tenant chart's commented KES example, tag and digest;
- the KES Kustomize examples (`tenant-kes-encryption`, `-gcp`,
  `tenant-certmanager-kes`);
- the Kind KES test (`testing/console-tenant+kes.sh`).

The upgrade text of the release that carries this default is written with
that release.

## What aursu.2 asks of a Tenant's KES configuration

aursu.2 does not start with a configuration that lists
`tls.proxy.identities`, has `keystore.kes`, or has a policy rule with `*`
before its end. The Operator writes no KES configuration: it mounts the
Tenant's `spec.kes.kesSecret`. Checked here:

- the Kustomize examples and the chart's commented example have
  `tls.proxy` with `identities: []` and a header: accepted, it does
  nothing;
- their policy rules end with `*` or have none; no `keys:`, no
  `keystore.kes`;
- `testing/kes-config.yaml` has none of the three.

For a Tenant whose own KES configuration has one of them, the first KES pod
that the StatefulSet replaces does not start and reports the error; the
rolling update waits for it, and the other pods keep running aursu.1. The
release's upgrade text must say so.

The tag `2025-03-12T09-35-18Z.aursu.2` does not parse as a KES release time
either, so the KES pods start without `--auth=off`, as with aursu.1 (note 66,
"KES image tag and `--auth=off`").

## Why not the obvious alternatives

- **Keep aursu.1 as the default.** A Tenant without `spec.kes.image` would
  keep a KES whose `deny` rules written as globs deny nothing and whose
  `keys:` creates nothing.
- **Remove the empty `tls.proxy` blocks from the examples.** They load and
  do nothing; removing them is a cleanup, not part of the image change.
