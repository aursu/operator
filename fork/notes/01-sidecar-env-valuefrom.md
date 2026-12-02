# 01 - Tenant env `valueFrom` in config.env

## Problem

In current Operator releases (read in `v6.0.3`, `v7.1.1` and `master`), a
Tenant's `spec.env` does not reach MinIO as container environment. The sidecar image writes it into `/tmp/minio/config.env`, which
MinIO reads at start:

- the init container `validate-arguments` (`sidecar/pkg/validator`), before
  MinIO starts;
- the sidecar container (`sidecar/pkg/sidecar`), again on every change of the
  Tenant or of its configuration Secret.

Both build the file with `configuration.GetFullTenantConfig`, which copies
`spec.env` as is and writes only `env.Value`. A variable that takes its value
from a Secret has no `Value`, so it was written as an empty string:

```yaml
env:
  - name: MINIO_IDENTITY_OPENID_CLIENT_SECRET
    valueFrom:
      secretKeyRef: {name: oidc, key: client-secret}
```

became `export MINIO_IDENTITY_OPENID_CLIENT_SECRET=""`. MinIO started with an
empty client secret, without any error. `valueFrom` is valid in the CRD and
was resolved by Kubernetes while the variables were still container
environment, so manifests written for that behaviour broke silently.

## Change

- `configuration.ResolveEnvVars` replaces every `valueFrom.secretKeyRef` with
  the value it names. A missing Secret or key is an **error**. A reference
  marked `optional: true` is left out instead, as Kubernetes does for a
  container. `configMapKeyRef`, `fieldRef` and `resourceFieldRef` are errors:
  the Tenant's service account may read Secrets only, and a pod field has no
  meaning for a file shared by the whole Tenant.
- `GetFullTenantConfig` takes a `SecretGetter` and returns an error. It
  resolves the env on a copy of the Tenant; the precedence is unchanged:
  `spec.env` < `config.env` of the configuration Secret.
- **Validator:** an error stops the init container with the variable and
  the Secret named in the log. The pod does not start until the reference
  resolves; MinIO never starts with an empty value.
- **Sidecar:** an error leaves `config.env` as it was (the last good
  configuration) and is logged. A change of a Secret that the env refers to
  now rebuilds the file too; before, only the configuration Secret did.
  MinIO reads the file at start, so a new value takes effect when the pod
  restarts; this change does not restart pods.
- The sidecar no longer modifies the Tenant object in the informer cache
  (`EnsureDefaults` on a copy).

The Tenant's role already allows `get`, `list` and `watch` on Secrets of its
namespace, and the sidecar already watches them: no RBAC change.

Known limit, unchanged: `config.env` values are written in double quotes
without escaping. A value with `"` or `$` in it is not safe in a Tenant env;
use the configuration Secret for such a value.

## Tests

- Unit: `TestResolveEnvVars` (plain value; resolved, one lookup per Secret;
  missing Secret; missing key; optional Secret and key left out;
  `configMapKeyRef` and `fieldRef` rejected; no Secret source),
  `TestReferencedSecrets`, `TestGetFullTenantConfigValueFrom` (resolved value
  written and Tenant unchanged; the configuration Secret still wins; an
  unresolvable reference returns an error and no content). The existing
  tests pass unchanged apart from the new signature.
- Live: a Tenant on a test cluster with the fork's sidecar image (OIDC client
  secret from a Secret; a missing Secret; a rotated Secret) - in the release
  report of `v7.1.1-aursu.1`.
