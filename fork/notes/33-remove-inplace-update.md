# 33 - MinIO's in-place update removed, with the Operator's update server

Date: 2026-12-09. The last item of part 4 of [note 22](22-operator-driven-restarts.md)
(issue #31): "`updateServer` removed". Decided by Alexander with the part 4 plan,
for the opt-out path too (2026-12-09). The Service went with it on his word the
same day.

## What

Upstream's way to update the MinIO binary is removed. On an image change of a
tenant on the `RollingUpdate` path (`v1.min.io/restarts: statefulset`), the
Operator used to:

1. pull the new image from its registry (`fetchArtifacts`, `artifacts.go`,
   `go-containerregistry`) and extract `minio`, `minio.sha256sum` and
   `minio.minisig` from its layers into `/tmp/webhook/v1/update`;
2. serve them over plain HTTP on port 4221 (`webhook.go`,
   `startUpgradeServer`), reached through the Service `operator`;
3. call `ServerUpdateV2` (`updateServer`): each server fetched the binary,
   checked the signature, overwrote its own binary and restarted in process;
4. then update the StatefulSets, which rolled the pods to the new image: every
   server restarted a second time.

Removed:

- `updateServer`, `fetchArtifacts`, `removeArtifacts` (`artifacts.go`);
- the update server: `webhook.go`, `startUpgradeServer`, the `us` field and its
  shutdown, its restart in `leaderRun`, `updatePath`;
- `common.UpgradeServerPort` and `common.WebhookAPIUpdate`;
- `Tenant.UpdateURL`, `ExtractTar`, `ErrTarFilesMissing` and their tests;
- `deleteOldConsoleDeployment`. It was called only from `updateServer`:
  upstream's cleanup of the separate console after an update to
  RELEASE.2021-07-27;
- the Service `operator` (port 4221) in the chart
  (`templates/operator-service.yaml`) and in `resources/base/service.yaml`;
- the event `InPlaceUpdateSkipped` (note 23).

On the opt-out path an image change now goes straight to the StatefulSet
update, as it already did for every image without `minio.minisig`.

## Why

- **The fork's images never had it.** They carry no `minio.minisig`. Since note
  23 the Operator only skipped the attempt for them.
- **The default mode does not use it.** Since `.8` it is not called there. With
  note 32 a new image is patched into the `minio` container in about 1 s. An
  in-process update in front of that would restart every server twice.
- **What it needs is a risk** (report 08, finding 1):
  - the server process must be able to overwrite its own binary;
  - the Operator pulls images and serves binaries over an unauthenticated
    HTTP port;
  - the signature is checked against a key the fork does not control (note 14).
- **One path for an image change instead of two.**

## Consequences

- **A signed upstream image under the opt-out** now rolls one pod at a time,
  like any other image. That is the window of MinIO's start-up rule in
  `install.md`. For the fork's images nothing changes.
- **`mc admin update` by hand still works.** It is the server's own path, with
  the server's own key. The Operator no longer calls it.
- **The Service `operator`:**
  - `helm upgrade` deletes it;
  - with Kustomize it stays until deleted by hand (`upgrade.md`).
- **Not changed:**
  - the leader label `operator: leader`, which the Operator still puts on its
    leading pod. It was the Service's selector. It is harmless, and it shows
    which pod leads;
  - the admin client built in `syncHandler`. It no longer serves the update,
    but building it checks that the root credentials are there
    (`StatusTenantCredentialsNotSet`), so it stays as a check.
- **`go.mod` not tidied here.** `docker/cli`, `go-containerregistry` and their
  indirect modules are no longer imported. Unused requirements do not break
  the build. `go mod tidy` on `master` already shows older drift
  (structured-merge-diff v4, randfill, yaml, go-cmp). Both go into a tidy
  change of their own.

## Why not the obvious alternatives

- **Keep it for the opt-out.** The opt-out exists to keep the StatefulSet's
  own roll. The in-process update was an upstream extra in front of it, which
  the fork's images never used.
- **Keep the Service without a backend.** A Service whose port leads nowhere
  only misleads someone looking for what the Operator serves.

## Verification

On media-gw, Go 1.27.4:

- `go build ./...` and `go vet` clean; the sidecar module builds and its tests
  pass.
- gofumpt v0.9.2 clean. golangci-lint v2.15.0: 0 issues. It found
  `deleteOldConsoleDeployment` unused, and it was removed.
- `go test -race ./pkg/...`: ok.
- Kind: the opt-out step of `operator-restarts.sh` waits for the pods on the
  new image, without `InPlaceUpdateSkipped`. The helm jobs render the chart
  without the Service.
