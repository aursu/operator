# 76 — CRD reference: a stray quote in `pools.securityContext`

Date: 2026-12-24. The `pools.securityContext` comment that #96 (note 74) wrote
ended with "the containers' security context". The documentation site converts
`docs/tenant_crd.adoc` with Python asciidoc, which takes a backquote followed
later in the same paragraph by an apostrophe as a single-quoted span (`` `text' ``).
On the site, from `v7.1.1-aursu.19`, the description read
"(‘runAsNonRoot: true<code>, `runAsUser</code>, …".

## What changed

- `pkg/apis/minio.min.io/v2/types.go`, `Pool.SecurityContext`: "the defaults of
  the security context of the containers".
- `docs/tenant_crd.adoc`, regenerated with `make regen-crd-docs`: that line only.

## How it was checked

The documentation site's own conversion (`sync-minio-operator-crd.sh` of
aursu/docs, with Debian's `asciidoc-base` and `pandoc`) was run on the
regenerated adoc: the Tenant reference has no `‘` left, and the defaults read
"(<code>runAsNonRoot: true</code>, <code>runAsUser</code>, …". Before the change
the same conversion gave one `‘`, in this description only.

## Why not fix it in aursu/docs

The site build regenerates the CRD reference from the latest Operator tag, so a
local edit there is overwritten. The fix reaches the site with the next tag.

## Why reword rather than escape

Rewording the one sentence removes the apostrophe and leaves the comment
readable in Go, in `kubectl explain`-style tools and on GitHub. The
`containerSecurityContext` description also has an apostrophe ("the pool's"),
but before its backquotes, so it renders correctly and stays as it is.
