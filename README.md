# MinIO Operator

> **This is [aursu/operator](https://github.com/aursu/operator), a maintained fork of the
> archived MinIO Operator.** Releases are the tags `v7.1.1-aursu.<N>`
> ([Releases](https://github.com/aursu/operator/releases)); images
> `ghcr.io/aursu/minio/operator` and `ghcr.io/aursu/minio/operator-sidecar`; the charts are
> installed from this repository, not from a Helm repository.
> Install: [fork/install.md](fork/install.md). Upgrade from the upstream Operator or an
> earlier fork release: [fork/upgrade.md](fork/upgrade.md). What the fork changes and why:
> [fork/README.md](fork/README.md). The upstream text below is kept; where it installed
> upstream's Operator, it now installs the fork's.

[![build](https://img.shields.io/badge/build-passing-green.svg)](https://github.com/aursu/operator/actions) [![license](https://img.shields.io/badge/license-AGPL%20V3-blue)](https://github.com/aursu/operator/blob/master/LICENSE)

[![MinIO](https://raw.githubusercontent.com/minio/minio/master/.github/logo.svg?sanitize=true)](https://min.io)

MinIO is a Kubernetes-native high performance object store with an S3-compatible API. The
MinIO Kubernetes Operator supports deploying MinIO Tenants onto private and public
cloud infrastructures ("Hybrid" Cloud).

This README provides a high level description of the MinIO Operator and
quickstart instructions. See https://aursu.github.io/minio/ for
complete documentation on the MinIO Operator.

## Table of Contents

* [Architecture](#architecture)
* [Deploy the MinIO Operator and Create a Tenant](#deploy-the-minio-operator-and-create-a-tenant)
    * [Prerequisites](#prerequisites)
    * [Procedure](#procedure)

# Architecture

Each MinIO Tenant represents an independent MinIO Object Store within
the Kubernetes cluster. The following diagram describes the architecture of a
MinIO Tenant deployed into Kubernetes:

![Tenant Architecture](docs/images/architecture.png)

# Deploy the MinIO Operator and Create a Tenant

This procedure installs the MinIO Operator and creates a 4-node MinIO Tenant for supporting object storage operations in
a Kubernetes cluster.

## Prerequisites

### Kubernetes 1.30.0 or Later

Starting with Operator v7.1.1, MinIO requires Kubernetes version 1.30.0 or later.

This procedure assumes the host machine has [`kubectl`](https://kubernetes.io/docs/tasks/tools) installed and configured
with access to the target Kubernetes cluster.

### MinIO Tenant Namespace

MinIO supports no more than *one* MinIO Tenant per Namespace. The following `kubectl` command creates a new namespace
for the MinIO Tenant.

```sh
kubectl create namespace minio-tenant
```

### Tenant Storage Class

The MinIO Kubernetes Operator automatically generates Persistent Volume Claims (`PVC`) as part of deploying a MinIO
Tenant.

The Operator creates each `PVC` from the pool's `volumeClaimTemplate`. Without a `storageClassName` there, the `PVC`
uses the cluster's default
[`Storage Class`](https://kubernetes.io/docs/concepts/storage/storage-classes/); the example used below asks for the
class `standard`. If the storage class cannot support the generated `PVC`, the tenant may fail to deploy.

MinIO Tenants *require* that the `StorageClass` sets `volumeBindingMode` to `WaitForFirstConsumer`. The
default `StorageClass` may use the `Immediate` setting, which can cause complications during `PVC` binding. MinIO
strongly recommends creating a custom `StorageClass` for use by `PV` supporting a MinIO Tenant.

The following `StorageClass` object contains the appropriate fields for supporting a MinIO Tenant using
[MinIO DirectPV-managed drives](https://github.com/minio/directpv):

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: directpv-min-io
provisioner: kubernetes.io/no-provisioner
volumeBindingMode: WaitForFirstConsumer
```

### Tenant Persistent Volumes

The MinIO Operator generates one Persistent Volume Claim (PVC) for each volume in the tenant. The cluster *must* have
sufficient [Persistent Volumes](https://kubernetes.io/docs/concepts/storage/persistent-volumes/) that meet the capacity
requirements of each PVC for the tenant to start correctly. For example, deploying a Tenant with 16 volumes requires
16. If each PVC requests 1TB capacity, then each PV must also provide *at least* 1TB of capacity.

MinIO recommends using the [MinIO DirectPV Driver](https://github.com/minio/directpv) to automatically provision
Persistent Volumes from locally attached drives. This procedure assumes MinIO DirectPV is installed and configured.

For clusters which cannot deploy MinIO DirectPV,
use [Local Persistent Volumes](https://kubernetes.io/docs/concepts/storage/volumes/#local). The following example YAML
describes a local persistent volume:

The following YAML describes a `local` PV:

```yaml
apiVersion: v1
kind: PersistentVolume
metadata:
  name: <PV-NAME>
spec:
  capacity:
    storage: 1Ti
  volumeMode: Filesystem
  accessModes:
    - ReadWriteOnce
  persistentVolumeReclaimPolicy: Retain
  storageClassName: local-storage
  local:
    path: </mnt/disks/ssd1>
  nodeAffinity:
    required:
      nodeSelectorTerms:
        - matchExpressions:
            - key: kubernetes.io/hostname
              operator: In
              values:
                - <NODE-NAME>
```

Replace values in brackets `<VALUE>` with the appropriate value for the local drive.

You can estimate the number of PVC by multiplying the number of `minio` server pods in the Tenant by the number of
drives per node. For example, a 4-node Tenant with 4 drives per node requires 16 PVC and therefore 16 PV.

MinIO *strongly recommends* using the following CSI drivers for creating local PV to ensure best object storage
performance:

- [MinIO DirectPV](https://github.com/minio/directpv)
- [Local Persistent Volume](https://kubernetes.io/docs/concepts/storage/volumes/#local)

## Procedure

### 1) Install the MinIO Operator via Kustomization

The standard `kubectl` tool ships with support
for [kustomize](https://kubernetes.io/docs/tasks/manage-kubernetes-objects/kustomization/) out of the box, so you can
use that to install MinIO Operator. Replace `<release>` with the newest
`v7.1.1-aursu.<N>` [tag](https://github.com/aursu/operator/tags):

```sh
kubectl apply --server-side -k 'github.com/aursu/operator?ref=<release>'
```

Server-side apply is recommended for the large Tenant CRD, not required
([fork/install.md](fork/install.md), "The Application"). Helm and Argo CD:
[fork/install.md](fork/install.md).

Run the following command to verify the status of the Operator:

```sh
kubectl get pods -n minio-operator
```

The output resembles the following:

```sh
NAME                              READY   STATUS    RESTARTS   AGE
minio-operator-69fd675557-lsrqg   1/1     Running   0          99s
minio-operator-69fd675557-x7m2p   1/1     Running   0          99s
```

The Operator runs two replicas on different nodes; one of them leads. On a one-node cluster the second replica stays
`Pending`.

### 2) Build the Tenant Configuration

We provide a variety of examples for creating MinIO Tenants in the `examples` directory. The following example creates a
4-node MinIO Tenant with 4 volumes per node:

```sh
kubectl apply -k 'github.com/aursu/operator/examples/kustomization/base?ref=<release>'
```

### 3) Connect to the Tenant

Use the following command to list the services created by the MinIO
Operator:

```sh
kubectl get svc -n NAMESPACE
```

Replace `NAMESPACE` with the namespace for the MinIO Tenant. The output
resembles the following:

```sh
NAME                             TYPE            CLUSTER-IP        EXTERNAL-IP   PORT(S)      
minio                            ClusterIP       10.104.10.9       <none>        443/TCP
myminio-console                  ClusterIP       10.104.216.5      <none>        9443/TCP
myminio-hl                       ClusterIP       None              <none>        9000/TCP
```

Applications *internal* to the Kubernetes cluster should use the `minio` service for performing object storage
operations on the Tenant.

Administrators of the Tenant should use the `myminio-console` service to access the MinIO Console and manage the
Tenant, such as provisioning users, groups, and policies for the Tenant.

MinIO Tenants deploy with TLS enabled by default, where the MinIO Operator uses the
Kubernetes `certificates.k8s.io` API to generate the required x.509 certificates. Each
certificate is signed using the Kubernetes Certificate Authority (CA) configured during
cluster deployment. While Kubernetes mounts this CA on Pods in the cluster, Pods do
*not* trust that CA by default. You must copy the CA to a directory such that the
`update-ca-certificates` utility can find and add it to the system trust store to
enable validation of MinIO TLS certificates:

```sh

cp /var/run/secrets/kubernetes.io/serviceaccount/ca.crt /usr/local/share/ca-certificates/
update-ca-certificates
```

For applications *external* to the Kubernetes cluster, you must configure
[Ingress](https://kubernetes.io/docs/concepts/services-networking/ingress/) or a
[Load Balancer](https://kubernetes.io/docs/concepts/services-networking/service/#loadbalancer) to
expose the MinIO Tenant services. Alternatively, you can use the `kubectl port-forward` command
to temporarily forward traffic from the local host to the MinIO Tenant. With `spec.exposeServices` the Operator makes
the `minio` and console services of type `LoadBalancer`.

# License

Use of MinIO Operator is governed by the GNU AGPLv3 or later, found in the [LICENSE](./LICENSE) file.

# Explore Further

[MinIO Hybrid Cloud Storage Documentation](https://aursu.github.io/minio/)

- [Deploy MinIO Operator on Kubernetes](https://aursu.github.io/minio/operations/deployments/k8s-deploy-minio-on-kubernetes.html)
- [Deploy a MinIO Tenant](https://aursu.github.io/minio/operations/deployments/k8s-deploy-minio-tenant-on-kubernetes.html)
- [Configure TLS/SSL for MinIO Tenants](https://aursu.github.io/minio/operations/network-encryption.html)

[Github Resources](https://github.com/aursu/operator/blob/master/docs/)

- [Examples for MinIO Tenant Settings](https://github.com/aursu/operator/blob/master/docs/examples.md)
- [Custom Hostname Discovery](https://github.com/aursu/operator/blob/master/docs/custom-name-templates.md)
- [PodSecurityPolicy (upstream history; removed in Kubernetes 1.25)](https://github.com/aursu/operator/blob/master/docs/pod-security-policy.md)
- [Deploy MinIO Tenant with KES](https://github.com/aursu/operator/blob/master/docs/kes.md)
- [Tenant API Documentation](docs/tenant_crd.adoc)
- [Policy Binding API Documentation](docs/policybinding_crd.adoc)
