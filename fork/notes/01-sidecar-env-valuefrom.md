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

`config.env` values are written in double quotes without escaping.
**Correction (2026-12-03, review):** the first version of this note said a
value with `"` or `$` was not safe. It is: MinIO reads the file itself
(`minioEnvironFromFile`, line by line), strips one pair of outer quotes and
nothing else, and no shell reads it. What breaks the file is a **line
break** in a value; see below.

### Changes after review (2026-12-03)

- **Line breaks.** A value with `\n` or `\r` (a PEM key in a Secret, for
  one) split its line, and MinIO refused the file at start
  ("envEntry malformed"). `ResolveEnvVars` now returns an error naming the
  variable (and the Secret and key) instead, for Secret values and plain
  values alike.
- **`optional` skips only a missing Secret.** Before, any error reading the
  Secret (a failing API call in the init container) left the variable out
  silently. Kubernetes skips an optional reference only when the Secret
  does not exist; now so does this code (`apierrors.IsNotFound`).
- **A Secret created after the reference.** The sidecar handled updates of
  referenced Secrets but not their creation, so a running pod never got the
  value of a Secret created later (External Secrets creates it after the
  Tenant exists). The Secret informer now also handles additions; the
  Secrets listed at sidecar start-up are skipped, the init container has
  just built `config.env` from them.

### Upgrading clusters

A behaviour change for existing Tenants: a `spec.env` entry with
`valueFrom` that cannot be resolved (a missing Secret or key, a
`configMapKeyRef`, a `fieldRef`) used to start MinIO with an empty value;
now a new pod stops in its init container. Before rolling this Operator
out, list every Tenant's `valueFrom` entries:

```sh
kubectl get tenants -A -o json | jq -r '.items[] | .metadata.namespace + "/" +
  .metadata.name + ": " + ((.spec.env // []) | map(select(.valueFrom)) |
  map(.name) | join(", "))'
```

## Tests

- Unit: `TestResolveEnvVars` (plain value; resolved, one lookup per Secret;
  missing Secret; missing key; optional Secret and key left out;
  `configMapKeyRef` and `fieldRef` rejected; no Secret source),
  `TestReferencedSecrets`, `TestGetFullTenantConfigValueFrom` (resolved value
  written and Tenant unchanged; the configuration Secret still wins; an
  unresolvable reference returns an error and no content). The existing
  tests pass unchanged apart from the new signature.
- Unit, added after review: an optional reference to a Secret that cannot
  be read is an error; a line feed or carriage return in a Secret value and
  a line break in a plain value are errors. These four fail on the first
  version and pass now.
- Kind (`test-tenant`, `check_tenant_env_valuefrom` in `testing/common.sh`):
  1. a Secret's value reaches `config.env`;
  2. a changed Secret is written again (two pods);
  3. a reference to a missing Secret keeps the last good file (both
     sidecars log the refusal);
  4. running pods get the value once that Secret is created, and the check
     passes only if the Tenant's `resourceVersion` stayed the same while
     they did: every Tenant update makes all sidecars rebuild `config.env`,
     so only an unchanged Tenant proves the Secret's creation brought it
     (`check_secret_creation_reaches_pods`; it waits until the Tenant has
     not changed for 20 s, and a change during the wait makes the attempt
     inconclusive, three are tried);
  5. a new pod stops in its init container (status 1, the log names the
     variable) and starts once its Secret exists.

  Control runs (#7: this branch without the Secret addition handler) passed
  two earlier versions of step 4. In the first, the Secret was created
  right after a pod restart; in the second, 0.15 s after the Tenant patch
  that pointed the variable at it. Both times the value arrived anyway,
  4.3 s after the Secret against 0.1 s with the handler - most likely
  through a Tenant update following the patch (not measured then; step 4
  now checks it). The control run must fail at step 4.
- Live: a Tenant on a test cluster with the fork's sidecar image (OIDC client
  secret from a Secret) - in the release report of `v7.1.1-aursu.1`.
