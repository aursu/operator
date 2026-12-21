# Tenant deployment examples with kustomize

This document explains various yaml files listed in
the [examples directory](https://github.com/aursu/operator/tree/master/examples/kustomization) used to deploy a Tenant
using MinIO Operator.

### Prerequisites

- kustomize/v4.3.0 https://kubectl.docs.kubernetes.io/installation/kustomize/

## MinIO Tenant with AutoCert TLS

MinIO Operator can automatically generate TLS secrets and mount these secrets to the MinIO and KES pods (
enabled by default). To disable this, set the `requestAutoCert` field to `false`.

You can deploy the pre-configured example by running the following command:

```$xslt
kustomize build examples/kustomization/base | kubectl apply -f -
```

## MinIO Tenant with Encryption enabled using Vault KMS

This example will deploy a MinIO tenant with Server Side Encryption using KES and Hashicorp Vault.

### Prerequisites

- Deploy `Vault` KMS in your cluster: `kubectl apply -f examples/vault/deployment.yaml`
- Expose vault via k8s-portforward: `kubectl port-forward svc/vault 8200` on a terminal
- Obtain the `Vault` Root token from the pod logs: `kubectl logs -l app=vault`
- Set the `Vault` token and address in the client:

  ```sh
  export VAULT_ADDR=http://localhost:8200
  export VAULT_TOKEN=TOKEN
  ```

- Enable role auth: `vault auth enable approle`
- Enable secrets k/v: `vault secrets enable kv`
- Create a new `KES` policy: `vault policy write kes-policy examples/vault/kes-policy.hcl`
- Create a new `KES` role based on the `KES`
  policy: `vault write auth/approle/role/kes-role token_num_uses=0 secret_id_num_uses=0 period=5m policies=kes-policy`
- Get the `app-role-id` and write it down: `vault read auth/approle/role/kes-role/role-id`
- Get the `app-role-secret-id` and write it down: `vault write -f auth/approle/role/kes-role/secret-id`

### Getting Started

- Open `examples/kustomization/tenant-kes-encryption/kes-configuration-secret.yaml`
- In the  `Vault` configuration replace `<YOUR APPROLE ID HERE>` for your `app-role-id`, `<YOUR APPROLE SECRET ID HERE>`
  for your `app-role-secret-id`.

You can deploy a preconfigured example by running the following command:

```$xslt
kustomize build examples/kustomization/tenant-kes-encryption | kubectl apply -f -
```

Verify data is encrypted by connecting directly to MinIO via `ingress controller` or using port-forward:

```$xslt
kubectl port-forward svc/minio 9000:443 -n tenant-kms-encrypted
mc alias set alias https://127.0.0.1:9000 minio minio123 --insecure
mc admin kms key status alias --insecure
Key: my-minio-key
   - Encryption ✔
   - Decryption ✔
```

## MinIO Tenant with TLS via customer provided certificates

This example will deploy a MinIO tenant with TLS using certificates provided by the user.

### Prerequisites

- You can generate certificates using `Vault CA`, `Openssl` or `Mkcert`, for this example we will
  use https://github.com/FiloSottile/mkcert
- Assuming your Tenant name is `myminio` and your namespace is `minio-tenant` you should generate the following
  certificate keypairs:

  ```sh
    mkcert "minio.minio-tenant.svc.cluster.local"
    mkcert "*.minio-tenant.svc.cluster.local"
    mkcert "*.myminio-hl.minio-tenant.svc.cluster.local"
  ```

`MinIO` will use the `minio.minio-tenant.svc.cluster.local` certificate for its service, the
`*.myminio-hl.minio-tenant.svc.cluster.local` certificate for inter-node communication and the
`*.minio-tenant.svc.cluster.local` certificate for bucket DNS (`<bucket>.minio-tenant.svc.cluster.local`).

Create `kubernetes secrets`  based on the previous certificates

```$xslt
kubectl create secret tls minio-tls-cert --key="minio.minio-tenant.svc.cluster.local-key.pem" --cert="minio.minio-tenant.svc.cluster.local.pem" -n minio-tenant
kubectl create secret tls minio-buckets-cert --key="_wildcard.minio-tenant.svc.cluster.local-key.pem" --cert="_wildcard.minio-tenant.svc.cluster.local.pem" -n minio-tenant
kubectl create secret tls minio-hl-cert --key="_wildcard.myminio-hl.minio-tenant.svc.cluster.local-key.pem" --cert="_wildcard.myminio-hl.minio-tenant.svc.cluster.local.pem" -n minio-tenant

# let the Operator trust mkcert's CA (a secret in the Operator's namespace, name starting with operator-ca-tls-)
kubectl create secret generic operator-ca-tls-mkcert --from-file=ca.crt="$(mkcert -CAROOT)/rootCA.pem" -n minio-operator
```

You need to provide those `kubernetes secrets` in your Tenant `YAML` overlay using the `externalCertSecret` fields, ie:

```$xslt
  externalCertSecret:
    - name: minio-tls-cert
      type: kubernetes.io/tls
    - name: minio-buckets-cert
      type: kubernetes.io/tls
    - name: minio-hl-cert
      type: kubernetes.io/tls
```

No example in this repository carries these secrets: add the `externalCertSecret` block above to a copy of
`examples/kustomization/base/tenant.yaml` (an overlay), then build and apply your overlay:

```$xslt
kustomize build <your overlay> | kubectl apply -f -
```

You can include all the certificates that you want in your Tenant and `MinIO` will serve them to its client
via [SNI](https://en.wikipedia.org/wiki/Server_Name_Indication)

## MinIO Tenant with TLS via customer provided certificates and Encryption enabled via Vault KMS

This example will deploy a minio tenant using mTLS certificates (authentication between `MinIO` and `KES`) provided by
the user, the data will be encrypted at rest

### Prerequisites

- Configure `Vault` the same way as in "MinIO Tenant with Encryption enabled using Vault KMS"
- Set the `app-role-id`, the `app-role-secret-id` and `key-prefix` in your KES configuration `YAML` file
- Assuming your Tenant name is `myminio` and namespace is `tenant-kms-encrypted` create all the certificates and
  secrets as in the previous step
- Generate new `KES` identity keypair (https://aursu.github.io/minio/kes/), this is needed for the authentication, `mTLS`
  between `MinIO` and `KES`:

  ```sh
    kes identity new --key="./app.key" --cert="app.cert" app
  ```

- Using the generated `app.key` and `app.cert` create a new kubernetes
  secret: `kubectl create secret tls minio-kes-mtls --key="app.key" --cert="app.cert"` -n tenant-kms-encrypted
  and provide that secret in the `externalClientCertSecret` field of your tenant `YAML` overlay (if the field doesn't
  exist add it)

  ```$xslt
  spec:
  ...
    externalClientCertSecret:
      name: minio-kes-mtls
      type: kubernetes.io/tls
  ```

- Leave `${MINIO_KES_IDENTITY}` in your KES configuration `YAML` (`kes-configuration-secret.yaml`): the Operator
  computes the identity of the client certificate (`app.cert`) and passes it to KES. To allow other identities as well,
  add them to the policy's `identities` (`kes identity of app.cert` prints one), ie:

  ```$xslt
    policy:
      my-policy:
        allow:
        - /v1/key/create/*
        - /v1/key/generate/*
        - /v1/key/decrypt/*
        identities:
        - ${MINIO_KES_IDENTITY}
        - bda5d8b6531d2f3bcd64e5ec73841bcb23ecb57b19c5f814e491ea2b2088995c
  ```

### Getting Started

The example `examples/kustomization/tenant-kes-encryption` does not set these certificates: add
`externalClientCertSecret` (the `app.cert` secret) and `externalCertSecret` to its `tenant.yaml` in an overlay, then
build and apply the overlay:

```$xslt
kustomize build <your overlay> | kubectl apply -f -
```

## MinIO Tenant with Services expose through NodePort

MinIO Operator can automatically generate `LoadBalancer` and `ClusterIP` type services when deploying tenants, however
there is one more way to expose your services in case you don't want to deal with `load balancers` or `ingress`
configurations and
that is `NodePort`. NodePort type services will be accessible by opening a port on each Kubernetes cluster node, read
more about [NodePort](https://kubernetes.io/docs/concepts/services-networking/service/#type-nodeport).

```$xslt
kustomize build examples/kustomization/tenant-nodeport  | kubectl apply -f -
```

### Additional Examples

For additional examples on how to deploy a tenant
with [LDAP](https://aursu.github.io/minio/operations/external-iam/configure-ad-ldap-external-identity-management.html)
or [OIDC](https://aursu.github.io/minio/operations/external-iam/configure-openid-external-identity-management.html)
you can look at the [examples directory](https://github.com/aursu/operator/tree/master/examples/kustomization)
