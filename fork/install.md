# Installing the fork's Operator with Argo CD

How to install a release of this fork, `v7.1.1-aursu.<N>`, with Argo CD, and what
to expect when it replaces an upstream MinIO Operator. Written for
`v7.1.1-aursu.3`. For a later release, change the tag; the chart follows it.

## What gets installed

| Part | Source |
|---|---|
| Chart | `helm/operator` in this repository, at the release tag. Charts are not published to a Helm or OCI registry yet: install from git. |
| Operator image | `ghcr.io/aursu/minio/operator:v7.1.1-aursu.3`, `sha256:e095f5e35a9d9fd4f9cb5272a1d9cc23b9a4e10dd6a85d309307d060de155d0d` |
| Sidecar image (init container and sidecar of every tenant pod) | `ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.3`, `sha256:2cd5cf88c72ac47f2029aabebd8289ccdec52e77288a9886115cbda9cfd55b5e`. The Operator picks it from its own release tag ([note 11](notes/11-default-images.md)); `operator.sidecarImage` is empty by default. |
| Default MinIO image for new tenants | `ghcr.io/aursu/minio:RELEASE.2026-12-03T07-45-06Z.aursu.8` |
| CRDs | `Tenant` and `PolicyBinding`, rendered by the chart (`operator.installCRDs: true`) |

The repository and all three images are public: Argo CD needs no repository
credentials and the nodes need no image pull secret. The images are built for
`linux/amd64` only.

## Requirements

- Kubernetes 1.30 or later.
- Nodes for the Operator's rolling update. The chart runs 2 Operator pods
  (`operator.replicaCount`) with a required pod anti-affinity by hostname: no two
  Operator pods on one node. A rolling update starts a new pod before an old one
  stops, so it needs **one more schedulable node than replicas** (3 for the
  default). With fewer, the new pod stays `Pending` (`didn't match pod
  anti-affinity rules`) and the sync never finishes. On a small cluster set
  `operator.replicaCount: 1`, or relax `operator.affinity`.

## The Application

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: minio-operator
  namespace: argocd
  # No resources-finalizer here: see "Deleting" below.
spec:
  project: default
  source:
    repoURL: https://github.com/aursu/operator
    path: helm/operator
    targetRevision: v7.1.1-aursu.3
    helm:
      # Must equal the release name of an existing installation; see below.
      releaseName: operator
      valuesObject: {}
  destination:
    server: https://kubernetes.default.svc
    namespace: minio-operator
  syncPolicy:
    syncOptions:
      - CreateNamespace=true
      - ServerSideApply=true
```

- **`targetRevision` is the tag**, not `master`. An upgrade is a change of this
  line.
- **`ServerSideApply=true`.** The `Tenant` CRD is about 245 KiB. Client-side apply
  keeps a copy of every object in the `last-applied-configuration` annotation,
  whose limit is 256 KiB; server-side apply does not.
- **`releaseName`.** The chart puts the release name into the Operator
  Deployment's selector (`app.kubernetes.io/instance`), and a selector cannot be
  changed. When Argo CD takes over an Operator installed with Helm, set
  `releaseName` to that Helm release's name (`helm list -n minio-operator`), or
  the sync fails on the Deployment. On a new cluster any name works; `operator` is
  the name the upstream documentation uses.

### Pinning the images by digest

To pin the release's images by digest rather than by tag:

```yaml
      valuesObject:
        operator:
          image:
            repository: ghcr.io/aursu/minio/operator@sha256
            digest: e095f5e35a9d9fd4f9cb5272a1d9cc23b9a4e10dd6a85d309307d060de155d0d
          sidecarImage:
            repository: ghcr.io/aursu/minio/operator-sidecar@sha256
            digest: 2cd5cf88c72ac47f2029aabebd8289ccdec52e77288a9886115cbda9cfd55b5e
```

Set both, or neither: once `sidecarImage` is set, the Operator uses it as given
and no longer follows its own release.

## Checking the installation

```sh
kubectl -n minio-operator rollout status deployment/minio-operator
kubectl -n minio-operator logs deployment/minio-operator | grep 'Sidecar image'
```

The log line must read:

```
Sidecar image for tenant pods: ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.3 (from operator release v7.1.1-aursu.3)
```

Then, for each tenant, every pod runs the sidecar of the release:

```sh
kubectl -n <tenant namespace> get pods -l v1.min.io/tenant=<tenant> \
  -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.initContainers[*].image}{" "}{.spec.containers[*].image}{"\n"}{end}'
```

## Replacing an upstream Operator

Tested from upstream `v6.0.3` and `v7.0.0`. The fork's sidecar differs from the upstream one, so **every tenant pod is
restarted once** when the fork's Operator takes over: the StatefulSet replaces the
pods one at a time (about 10 s each on a test cluster). Data and the tenant's
configuration are kept. After the restart, `spec.env[].valueFrom` values reach
`config.env` ([note 01](notes/01-sidecar-env-valuefrom.md)); with the upstream
sidecar they were written empty.

Plan this as a maintenance window, because of the first known issue below.

## Known issues

Measured on a test cluster with `v7.1.1-aursu.3`; the fixes are not decided yet.

1. **A tenant can lack quorum for 20–30 s after a rolling restart, while the
   Operator reports it healthy.** The MinIO container has no readiness probe, so
   the StatefulSet replaces the next pod as soon as the previous one runs, without
   waiting for the cluster. Right after the last pod, `/minio/health/cluster` can
   return 503 and writes fail (`Storage resources are insufficient for the write
   operation`); with `v7.1.1-aursu.3` the tenant's health stays `green`, from
   `v7.1.1-aursu.4` it shows the failed cluster check ([note
   12](notes/12-tenant-health-status.md)). Applies to every rolling restart: the
   Operator upgrade above, and the fallback of issue 2.
2. **Changing a tenant's `spec.image` does not update in place.** The Operator
   tries MinIO's in-place update first, which needs `minio.minisig` in the image;
   the fork's MinIO images do not ship it (`Tar file contains only 2 out of 3
   files`). The Operator then falls back to a rolling update of the StatefulSet;
   old and new versions run side by side for about as long as the restart takes.
3. **A MinIO pod that starts while the OpenID provider is unreachable is half
   up.** It serves S3 to the root user, but the console does not listen and IAM
   users are refused (`IAM sub-system not initialized yet`) until the provider is
   reachable again; it recovers within seconds of that. Pods that were already
   running are not affected. If every pod restarts during an outage of the OpenID
   provider, the way in is `mc` with the root credentials.

## Deleting

The chart renders the CRDs. If the Application carries the
`resources-finalizer.argocd.argoproj.io` finalizer, deleting the Application
deletes the CRDs, and Kubernetes then deletes **every Tenant** with them. Leave the
finalizer out (as above), and remove the CRDs by hand only when no tenant is left.
