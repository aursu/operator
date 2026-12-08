# 23 - no in-place update attempt for an image without update artifacts

Date: 2026-12-07. Part 1 of the delivery of [note 22](22-operator-driven-restarts.md)
(issue #31).

## What

- `pkg/apis/minio.min.io/v2/helper.go`: `ExtractTar` wraps the new
  `ErrTarFilesMissing` when the archive ends before every requested file
  was found. The message is otherwise unchanged ("Tar file contains only N
  out of M files").
- `pkg/controller/main-controller.go`, the image change path:
  - When `fetchArtifacts` fails with `ErrTarFilesMissing`, the Operator logs
    it, records a Normal event `InPlaceUpdateSkipped` on the Tenant, and
    goes straight on to update the pool StatefulSets in the same sync.
  - Any other error of `fetchArtifacts` stays an error, as before.
  - An image with all three files still takes MinIO's in-place update
    (`ServerUpdateV2`).
- `testing/tenant-hotfix-update.sh`: after the change from one fork image
  to the next, the Kind test waits up to 2 minutes for the event.

## Why

On an image change, the Operator first tries MinIO's in-place update. It
pulls the image, takes the largest layer and extracts `minio`,
`minio.sha256sum` and `minio.minisig`, to serve them to the servers'
`ServerUpdateV2`.

The fork's MinIO images have no `minio.minisig`. The extraction therefore
failed with `Tar file contains only 2 out of 3 files`, and the sync
returned an error. The tenant was left in `Updating MinIO Version`. Only
the next sync, after the queue's back-off, skipped the in-place block,
because the state is already `Updating MinIO Version`, and updated the
StatefulSets.

Every image change thus started with an error in the log and the status,
and lost 10-40 s:

- the office upgrade test: the failure came 14 s after the Operator start,
  then the StatefulSets got the new revision;
- the kind bench of report 08: 10-40 s.

Without the signature the in-place update cannot succeed anyway: MinIO
verifies it before swapping the binary. Missing artifacts therefore mean
"this image is not updatable in place", not "the update failed".

## Why not the obvious alternatives

- **Remove the in-place update now.** For an upstream image that carries
  the artifacts, it is the only way the Operator restarts all servers at
  once today. Without it, those tenants would roll one pod at a time, the
  worst case (note 22). It goes in part 4 of note 22, when the Operator
  patches the image on all pods itself.
- **Check for the signature before pulling the image.** A registry gives
  no file list without the layer, so the check would cost the same pull.
- **Retry the in-place update on the next sync.** The same image gives the
  same result.

## Effect

An image change on a tenant with a fork image updates the StatefulSets in
the sync that sees the change. There is no error, and the status no longer
shows a failed update first. The pods are replaced as before: by the
StatefulSet, or all at once by hand (`fork/upgrade.md` 2.4).

## Tests

- `TestExtractTarMissingFiles`:
  - all files extracted;
  - a missing signature gives `ErrTarFilesMissing`;
  - a file that is not gzip gives another error.
- Kind (`tenant-hotfix-update.sh`): aursu.6 to aursu.7, the event
  `InPlaceUpdateSkipped` within 2 minutes, then the data check as before.
