# 08 - config.env is replaced in one step, from the newest state

## Problem

Two weaknesses in how `/tmp/minio/config.env` is written, both upstream,
found while reviewing note 01:

1. **A reader can see half a file.** The init container (`validator`)
   and the sidecar wrote the file with `os.WriteFile`, which truncates
   it and then writes. MinIO reads `config.env` when it starts, and a
   pod's MinIO container restarts on its own (a crash, a liveness probe,
   `mc admin service restart`). A restart that reads the file between
   the truncate and the end of the write starts MinIO with part of its
   configuration, or none of it.
2. **The file written last could be built from older data.** The
   sidecar has two informers, tenants and Secrets, and each calls its
   handlers from its own goroutine, so two rebuilds can run at once.
   Each handler took its input partly from the event and partly from the
   other informer's cache, outside any lock. Example: a Secret handler
   reads tenant version 2 from the cache; the tenant handler then gets
   version 3 and writes its file; the Secret handler writes its file,
   built from version 2, over it. The file stays stale until the next
   event, which may be an hour away (the informers' resync) or never.

The window is small in both cases. The cost is a MinIO started with a
wrong or empty configuration, which is the failure note 01 exists to
prevent.

## Change

- `sidecar/pkg/common.WriteConfigFile(path, contents)` writes a
  temporary file next to `config.env` (`.config.env.*`, same directory,
  so the same file system), sets mode 0644 (as before), closes it and
  renames it over `config.env`. A rename within a directory is atomic:
  a reader opens either the old file or the new one. On any error the
  temporary file is removed and `config.env` is left as it was.
- The validator and the sidecar write through it.
- The sidecar builds the file in one function, `rebuildConfig`, under a
  mutex. It reads both inputs, the tenant and its configuration Secret,
  from the informers' caches while it holds the mutex. An informer
  updates its cache before it calls a handler, so whichever rebuild runs
  last sees the newest tenant and the newest Secret. The handlers only
  decide whether a rebuild is needed:
  - tenant updated (new resource version);
  - configuration Secret updated;
  - a Secret that `tenant.spec.env` takes a value from created or
    updated (note 01).

  `regenCfgWithTenant`, `regenCfgWithSecret` and `writeConfig` are
  replaced by `rebuildConfig`.

One behaviour detail: on a configuration Secret event the sidecar used
the Secret named by its `--config-name` argument; it now uses the one
the cached tenant names (`spec.configuration.name`), as the tenant event
always did. The two are the same: the Operator sets `--config-name` from
`spec.configuration.name`, and a change of it changes the StatefulSet,
which replaces the pods.

## Not done, and why

- **A lock only around the write**, keeping the handlers as they were,
  is the obvious smaller change. It does not fix problem 2: the inputs
  are read before the lock is taken, so the older build can still
  write last.
- **No `fsync`** before the rename. It would protect the file against a
  node crash, and after a node crash the pod starts again: the init
  container builds `config.env` anew before MinIO starts.
- **The validator still only logs a failed write** and lets the pod
  start, as upstream does. MinIO then starts without `config.env`,
  without root credentials, and fails; a separate change if wanted.
  (2026-12-05: done in note 15 — the validator exits with an error, so the
  pod does not start.)

## Tests

- `sidecar/pkg/common/config_file_test.go`: the file is created with
  the contents and mode 0644; an existing file (mode 0600, longer
  contents) is replaced and gets mode 0644; a failed rename (the target
  is a directory) leaves no temporary file; a missing directory is an
  error.
- The Kind check of note 01 (`check_tenant_env_valuefrom`) exercises the
  rebuild on every path the handlers take: tenant update, referenced
  Secret update, referenced Secret created after the reference, and a
  reference that cannot be resolved, which must leave the last good
  file.
- The race itself is not reproduced in a test; it needs two informers
  firing within the same few milliseconds.
