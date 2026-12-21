## Decommission a Pool in Operator

### Decommission using `mc`

First you need to pick a pool that you need to decommission. Name it exactly as the servers' arguments do:
`<tenant>-<pool name>-{0...<servers - 1>}.<tenant>-hl.<namespace>.svc.<cluster domain>` followed by the mount path
and `{0...<volumesPerServer - 1>}` (`mc admin decommission status myminio/` lists them).
```
mc admin decommission start myminio/ https://myminio-pool-0-{0...3}.myminio-hl.minio-tenant.svc.cluster.local/export{0...3}
```

Then monitor the status of the decommissioned pool
```
mc admin decom status myminio/
```

More details documentation available [here](https://aursu.github.io/minio/operations/deployments/baremetal-decommission-server-pool.html)

### Update `tenant.yaml`

After the pool says completed you can remove the pool from your `tenant.yaml` and apply the change using `kubectl apply -f <tenant.yaml>`.

#### Caveats

The Tenant CRD requires `spec.pools[].name`, and the Operator names a pool's StatefulSet `<tenant>-<pool name>`: keep
the names of the remaining pools unchanged when you remove one.
