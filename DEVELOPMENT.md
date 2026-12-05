# Development

## Deploy operator in K8s

With a Kubernetes cluster (local you can use Kind) in `./` run:

```
kubectl apply -k resources/ 
kubectl apply -k resources/base/
```

That will deploy an operator with a defined image.

## Deploy operator in K8s with custom image using Kind:

Build both images from `Dockerfile.release`, as the tests do (`testing/common.sh`):

```
docker build -f Dockerfile.release --target operator -t minio/operator:<YOUR_TAG> .
docker build -f Dockerfile.release --target sidecar -t minio/operator-sidecar:<YOUR_TAG> .
kind load docker-image minio/operator:<YOUR_TAG> minio/operator-sidecar:<YOUR_TAG>
```

Then use the operator image in the `minio-operator` deployment and set
`OPERATOR_SIDECAR_IMAGE=minio/operator-sidecar:<YOUR_TAG>` there (chart:
`operator.sidecarImage`). A development build has no sidecar image of its own and
stops at start-up without it ([fork/notes/11](fork/notes/11-default-images.md)).