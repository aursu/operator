# 84 — CRD reference: the fork's links and default images at the source

Date: 2026-12-24. Backlog row "CRD reference: upstream links and images at the
source" (found in R6, 2026-12-20).

The Go comments that the CRD reference is generated from still linked to
upstream: `min.io/docs/minio/kubernetes/upstream/...` and `docs.min.io/...`,
which redirect to MinIO's commercial product; `github.com/minio/kes` and its
wiki; and `minio/operator/.../examples/kes-secret.yaml`, a file the fork does
not have, labelled `console-secret.yaml`. The template's image attributes
named Docker Hub images (`minio/minio:RELEASE.2025-04-08…`, `minio/kes`,
`minio/mc`). `docs/*_crd.adoc` on GitHub showed them as they were; only the
documentation site mapped them, in aursu/docs `sync-minio-operator-crd.sh`
(docs note 53). `TenantList` had no section, because its type lacked the
`+kubebuilder:object:root` marker that crd-ref-docs looks for; the site turned
the link to it into text.

## What changed

- Comments in `pkg/apis/minio.min.io/v2` (`types.go`, `doc.go`) and
  `sts.min.io/v1beta1`, `v1alpha1` (`doc.go`) link to the fork:
  - TLS (`externalCertSecret`, `externalCaCertSecret`, `externalClientCertSecret`,
    `requestAutoCert`, the KES `externalCertSecret`):
    `operations/network-encryption.html#minio-tls-kubernetes` on the site. The
    upstream anchors (`#create-tenant-security-section`,
    `#procedure-command-line`) do not exist on the site's Tenant page, which
    has no TLS section;
  - `pools`: the site's Tenant deployment page; the Tenant and the
    `minio.min.io/v2` package: `operations/deployments/kubernetes.html`;
    PolicyBinding: `developers/sts-for-operator.html`;
  - KES: `github.com/aursu/minio-kes`; KES identities: the site's KES
    configuration page, `#policy-configuration`;
  - the KES configuration example:
    `examples/kustomization/tenant-kes-encryption/kes-configuration-secret.yaml`
    of this repository.
- `docs/templates/asciidoctor/gv_list.tpl` has placeholders for the images;
  `make regen-crd-docs` writes `DefaultMinIOImage` and `DefaultKESImage` of
  `constants.go` over them, linked to their ghcr.io package pages, and stops
  when either constant is missing. `:mc-image:` is gone: nothing uses it.
- `TenantList` has the `+kubebuilder:object:root=true` marker, as
  `PolicyBindingList` has; the reference gains its section.
- `docs/tenant_crd.adoc` and `docs/policybinding_crd.adoc` are regenerated.

## Why not

- **The images as plain text in the template.** They would go stale with each
  default image change, which is how the Docker Hub tags stayed; the constants
  are what the Operator uses.

## Checked

- Every new link target answers 200; the KES page has `id="policy-configuration"`.
- `make regen-crd` gives the same Kustomize CRDs with the marker as without it.
- `go build`, `go vet` and `go test ./pkg/...` pass; `gofmt` is clean.
- The site's conversion (`sync-minio-operator-crd.sh`, run against this tree)
  differs from the live page only by these links, the `TenantList` section,
  line wrapping and the changes since `.19` (notes 76, 78, 80). No new `‘`: the nine `’` are
  possessives, as on `master`. The one new "no output from filter" warning is
  the empty description of `TenantList.items`, as for `PolicyBindingList`.

## After this

The site's mappings for these links and its `TenantList` rule match nothing in
a reference from `.20` on; they can go from `sync-minio-operator-crd.sh` once
the site no longer builds an older release.
