# Adding capacity to a MinIO Tenant

This document explains how to expand an existing MinIO Tenant with Operator. This is only applicable to a Tenant (MinIO
Deployment) created by MinIO Operator.

MinIO expansion is done in terms of MinIO pools, read more about the design
in [MinIO Docs](https://github.com/aursu/minio/tree/master/docs/distributed).

## Getting Started

You can add capacity to the tenant by editing your tenant yaml.

```
kubectl -n NAMESPACE edit tenant TENANT_NAME
```

Modify the `.spec.pools` section to add an additional pool. For example, to add a pool of 4 servers with 4 drives each, modify the yaml
as:

```yaml
spec:
  pools:
      ...
        - servers: 4
    ## For naming of the pool, you can use any name, but keeping sequential numbers is recommended.
        name: pool-1
    ## volumesPerServer specifies the number of volumes attached per MinIO Tenant Pod / Server.
        volumesPerServer: 4
    ## This VolumeClaimTemplate is used across all the volumes provisioned for MinIO Tenant in this Pool.
        volumeClaimTemplate:
          metadata:
            name: data
          spec:
            accessModes:
              - ReadWriteOnce
            resources:
              requests:
                storage: 2Gi
```

**NOTE**: Important points to consider _before_ using Tenant expansion:

- The Operator creates one new StatefulSet for the new pool; the existing pools' StatefulSets and PVCs stay. The
  existing servers restart once, all at the same time, with the new pool in their arguments, so the tenant has a short
  period without write quorum ([fork/install.md](../fork/install.md), "Servers that restart").

- To reduce capacity, decommission a pool ([DECOMISSION.md](DECOMISSION.md)).

## Underlying Details in Tenant Expansion

### What are MinIO pools

A MinIO pool is a self-contained entity with same SLA's (read/write quorum) for each object. There are no limits on how
many pools can be combined. After adding of a pool, MinIO simply uses the least used pool. All pools are for all
purposes are invisible to an any application, and MinIO handles the pools internally.

### Rules of Adding pools

All pools share one standard parity: the parity of `MINIO_STORAGE_CLASS_STANDARD` if it is set, otherwise the default
parity of the first pool's erasure set size. MinIO refuses to start if a pool's erasure set size is less than twice that
parity. For example, with 16 drives per erasure set in the first pool (parity 4 by default), every new pool needs erasure
sets of at least 8 drives.

### Effects on KES/TLS Enabled Instance

If your MinIO Operator configuration has [KES](https://github.com/aursu/operator/blob/master/docs/kes.md)
or [Automatic TLS](https://github.com/aursu/operator/blob/master/docs/tls.md#automatic-tls) enabled, there
are additional considerations:

- The automatic certificate names the headless service with a wildcard (`*.<tenant>-hl.<namespace>.svc.<cluster
  domain>`), so it already covers the servers of a new pool. The Operator does not replace it on expansion, and it
  approves its own certificate signing requests.

- If you're using your own certificates, as
  explained [here](https://github.com/aursu/operator/blob/master/docs/tls.md#pass-certificate-secret-to-tenant), please
  ensure to use/update proper certificates that allow older and new MinIO nodes.

## Downtime

Adding a pool restarts all existing servers at the same time, so that each one starts with the new pool in its
arguments. No PVC is deleted. Until the servers are back, MinIO returns errors for read and write operations; the fork's
tests measure about 10 seconds without write quorum ([fork/install.md](../fork/install.md), "Servers that restart").
