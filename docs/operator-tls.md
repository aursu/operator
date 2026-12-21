# Passing custom Certs/CAs to Operator

To configure MinIO Operator to trust custom certificates, create a secret whose name starts with `operator-ca-tls-` in
the Operator's namespace, with the CA certificate under the key `ca.crt`, `public.crt` or `tls.crt`:

```shell
kubectl create secret generic operator-ca-tls-custom -n minio-operator --from-file=ca.crt=path/to/ca.crt
```

The Operator reads every such secret through the Kubernetes API and adds the certificates to the CAs it trusts, together
with the system CAs and the cluster's CA. It picks up a new or changed secret without a restart; no volume needs to be
added to the `minio-operator` deployment.
