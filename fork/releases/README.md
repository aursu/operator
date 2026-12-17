# Release texts

One file per release, `<tag>.md` (for example `v7.1.1-aursu.13.md`), for the
GitHub Release page of that tag (`.github/workflows/github-release.yml`,
[note 64](../notes/64-github-releases.md)):

- line 1: a short summary; the Release title is `<tag> — <summary>`;
- the rest: the Release text, Markdown. The workflow appends both images with
  the digests the registry serves, and links to `install.md`, `upgrade.md` and
  the notes at that tag.

These texts are for people who run the Operator: say what changed for a tenant
or an administrator, what an upgrade from the previous release does, and the
pull request numbers. How a change was built and tested stays in
[`fork/notes/`](../notes/).

**Order.** The file goes into `master` in the release pull request, **before**
the tag: "Release images" reads it from the tagged commit and refuses a tag
without it before anything is published. A text corrected later is applied by
running "GitHub Release" by hand on `master` with the tag and `update: true`.

The texts of `v7.1.1-aursu.1` … `.12` were written on 2026-12-17, when the
Releases were created for the tags that existed (note 64).
