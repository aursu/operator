# Custom Hostname Discovery

> **Not available in this fork's releases.** The Operator has the template code, but no command-line flag reaches
> it: `minio-operator --hosts-template … controller` and `minio-operator controller --hosts-template …` both stop with
> `flag provided but not defined: -hosts-template` (checked on `v7.1.1-aursu.17`). The text below describes the
> code as it is.

This document explains how to control the names used for host discovery. This allows us to discover hosts using external
name services, which is useful for serving with trusted certificates.

## Getting Started

If MinIO Tenant is named `myminio`, then the four servers of its pool `pool-0` will be
called `myminio-pool-0-0`, `myminio-pool-0-1`, `myminio-pool-0-2`, and `myminio-pool-0-3`. If all of your hosts are
available at the domain `example.com` then you can use the `--hosts-template` flag
in [MinIO Operator Deployment yaml](https://github.com/aursu/operator/blob/master/resources/base/deployment.yaml) to update
discovery. This will generate the discovery string `myminio-pool-0-{0...3}.example.com`.

```yaml
  containers:
    - command:
        - /minio-operator
        - --hosts-template
        - '{{.StatefulSet}}-{{.Ellipsis}}.example.com'
```

The following fields can be configured:

| Field       | Description                                                                                              |
|-------------|----------------------------------------------------------------------------------------------------------|
| StatefulSet | The name of the pool's StatefulSet, `<tenant>-<pool name>` (e.g. `myminio-pool-0`).                     |
| CIService   | The name of the tenant's service, always `minio`.                                                        |
| HLService   | The name of the headless service, `<tenant>-hl` (e.g. `myminio-hl`).                                     |
| Ellipsis    | Host numbers counted across pools: `{0...3}` for a first pool of 4 servers, `{4...7}` for a second one.  |
| Domain      | The cluster domain, either `cluster.local` or the contents of the `CLUSTER_DOMAIN` environment variable. |
