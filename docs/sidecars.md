# Configuring Sidecars for a Tenant

This document explains how to configure sidecars for your MinIO Tenant.

Sidecars are containers that run in the same pod as the MinIO container, this makes it so they run together on the same machine and have the ability to communicate with each other over `localhost`.

## Getting Started

### Prerequisites

- MinIO Operator up and running as explained in the [document here](https://github.com/aursu/operator/blob/master/fork/install.md).

## Sidecars Configuration

Sidecars Configuration is a part of Tenant yaml. 

The following example configures a warp container to run in the same pod as the MinIO pod.

```yaml
...
  sideCars:
    containers:
      - name: warp
        image: minio/warp:v0.3.21
        args:
          - client
        ports:
          - containerPort: 7761
            name: http
            protocol: TCP
```

**Note:** the MinIO Service for the tenant won't expose the ports added in the sidecar. It's up to the user to expose these ports with their own services.

A complete list of values is available [here](tenant_crd.adoc#k8s-api-github-com-minio-operator-pkg-apis-minio-min-io-v2-sidecars) in the API reference.