# MinIO ![license](https://img.shields.io/badge/license-AGPL%20V3-blue)

> **Fork:** this chart is from [aursu/operator](https://github.com/aursu/operator), a
> maintained fork of the archived MinIO Operator. Its charts are not published to a Helm
> repository: install from a checkout of a release tag `v7.1.1-aursu.<N>`, as in
> [fork/install.md](../../fork/install.md) (Helm and Argo CD); upgrading from upstream:
> [fork/upgrade.md](../../fork/upgrade.md). `https://operator.min.io/` serves upstream's
> charts, which run upstream's images.

[MinIO](https://min.io) is a High Performance Object Storage released under GNU AGPLv3 or later. It is API compatible
with Amazon S3 cloud storage service. Use MinIO to build high performance infrastructure for machine learning, analytics
and application data workloads.

For more detailed documentation please visit [here](https://aursu.github.io/minio/)

Introduction
------------

This chart bootstraps MinIO Operator on a [Kubernetes](http://kubernetes.io) cluster using the [Helm](https://helm.sh) package manager.

Get the chart
-------------

Not for this fork (see the note at the top): its charts are installed from a checkout.

```bash
git clone --branch <release> --depth 1 https://github.com/aursu/operator.git
```

Installing the Chart
--------------------

Install this chart using:

```bash
helm install \
  --namespace minio-operator \
  --create-namespace \
  minio-operator operator/helm/operator
```

The command deploys MinIO Operator on the Kubernetes cluster in the default configuration.

Creating a Tenant
-----------------

Once the MinIO Operator Chart is successfully installed, create a MinIO Tenant using:

```bash
helm install --namespace tenant-ns \
  --create-namespace tenant operator/helm/tenant
```

This creates a 4 Node MinIO Tenant (cluster). To change the default values, take a look at various [values.yaml](https://github.com/aursu/operator/blob/master/helm/tenant/values.yaml).
