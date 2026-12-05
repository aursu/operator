# Using PodSecurityPolicy for MinIO Pods [![Slack](https://slack.min.io/slack?type=svg)](https://slack.min.io)

This document explains how to apply `PodSecurityPolicy` to MinIO Pods created by the MinIO Operator. A Pod Security Policy is a cluster-level resource that controls security sensitive aspects of the pod specification. Read more in [Kubernetes PodSecurityPolicy Documentation](https://kubernetes.io/docs/concepts/policy/pod-security-policy/).

> **Fork:** `PodSecurityPolicy` was removed in Kubernetes 1.25, and this fork supports
> Kubernetes 1.30 and later ([fork/install.md](../fork/install.md), "Requirements"). This
> page is upstream's history; use Pod Security Admission instead. The example
> [examples/kustomization/tenant-PodSecurityPolicies](../examples/kustomization/tenant-PodSecurityPolicies)
> still holds upstream's `PodSecurityPolicy` objects, which such a cluster rejects.

## Getting Started

Use the example to apply a custom `PodSecurityPolicy` to all the MinIO Pods created by the Operator.

```
kubectl create -f tenant-pod-security-policy.yaml   # upstream's example, no longer in the repository
```

This file creates a custom PodSecurityPolicy. Then it creates a `ClusterRole` attached to the `PodSecurityPolicy`. Finally a `ClusterRoleBinding` bounds the `ClusterRole` to a `ServiceAccount` which is added to all the MinIO Pods created by the MinIO Operator.
