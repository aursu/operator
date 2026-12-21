# MinIO Operator KES Configuration

This document explains how to enable KES with MinIO Operator.

## Getting Started

### Prerequisites

- MinIO Operator up and running as explained in the [document here](https://github.com/aursu/operator/blob/master/fork/install.md).
- KES requires a KMS backend in its
  [configuration](../examples/kustomization/tenant-kes-encryption/kes-configuration-secret.yaml), for example HashiCorp
  Vault, AWS Secrets Manager, GCP Secret Manager or Azure Key Vault
  ([KES integrations](https://aursu.github.io/minio/kes/)). Set up the KMS backend before setting up KES.

### Create MinIO Tenant

We have an example Tenant with KES encryption available
at [examples/kustomization/tenant-kes-encryption](../examples/kustomization/tenant-kes-encryption).

Set the Vault endpoint and AppRole in its `kes-configuration-secret.yaml` first, then install the example from the
release you run (`<release>`, for example `v7.1.1-aursu.17`):

```shell
kubectl apply -k 'github.com/aursu/operator/examples/kustomization/tenant-kes-encryption?ref=<release>'
```

## KES Configuration

KES Configuration is a part of Tenant yaml file. Check the sample
file [available here](../examples/kustomization/tenant-kes-encryption/tenant.yaml).
The config offers below options

### KES Fields

| Field              | Description                                                                                                                                                                       |
|--------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| spec.kes           | Defines the KES configuration. Refer [this](https://aursu.github.io/minio/kes/)                                                                                                   |
| spec.kes.replicas  | Number of KES pods to be created. Default `2`.                                                                                                                                    |
| spec.kes.image     | Defines the KES image. Default `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.1`.                                                                                                  |
| spec.kes.kesSecret | Secret to specify KES Configuration. This is a mandatory field.                                                                                                                   |
| spec.kes.annotations, spec.kes.labels | Annotations and labels for the KES pods.                                                                                                                       |

A complete list of values is available [here](tenant_crd.adoc#k8s-api-github-com-minio-operator-pkg-apis-minio-min-io-v2-kesconfig) in the API reference.
