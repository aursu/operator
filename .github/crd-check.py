#!/usr/bin/env python3
"""Check that the generated CRD files are what the API types generate.

The CRD reference (docs/*_crd.adoc, `make regen-crd-docs`, fork note 69) and
the CRD manifests (resources/base/crds and their Helm copies in
helm/operator/templates, `make regen-crd`, fork note 82) are generated from the
types in pkg/apis, with the generators at the versions the Makefile pins. This
script runs both targets in the working tree and fails when any of their files
changes: a change to the types, a generator or its templates has to come with
the regenerated files.

Usage: crd-check.py
Exit code: 0 in step, 1 a generated file differs, 2 a generator failed.
"""

from __future__ import annotations

import subprocess
import sys

# Each make target with the files it writes.
TARGETS = {
    "regen-crd-docs": (
        "docs/tenant_crd.adoc",
        "docs/policybinding_crd.adoc",
    ),
    "regen-crd": (
        "resources/base/crds/minio.min.io_tenants.yaml",
        "resources/base/crds/sts.min.io_policybindings.yaml",
        "helm/operator/templates/minio.min.io_tenants.yaml",
        "helm/operator/templates/sts.min.io_policybindings.yaml",
    ),
}


def regenerate(target: str) -> bool:
    result = subprocess.run(["make", target], check=False)
    return result.returncode == 0


def differences(files: tuple[str, ...]) -> str:
    result = subprocess.run(
        ["git", "diff", "--", *files],
        check=True,
        capture_output=True,
        text=True,
    )
    return result.stdout


def main() -> int:
    in_step = True
    for target, files in TARGETS.items():
        if not regenerate(target):
            print(f"make {target} failed", file=sys.stderr)
            return 2
        diff = differences(files)
        if not diff:
            continue
        in_step = False
        print(diff)
        print(
            f"These files differ from what the API types generate: run "
            f"`make {target}` and commit " + " and ".join(files) + ".",
            file=sys.stderr,
        )
    if in_step:
        print("The CRD reference and manifests are in step with the API types.")
        return 0
    return 1


if __name__ == "__main__":
    sys.exit(main())
