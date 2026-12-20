#!/usr/bin/env python3
"""Check that the CRD reference in docs/ is what the API types generate.

docs/tenant_crd.adoc and docs/policybinding_crd.adoc are generated from the
types in pkg/apis by `make regen-crd-docs` (crd-ref-docs at the version the
Makefile pins). This script runs that target in the working tree and fails
when either file changes: a change to the types, the generator's templates or
its configuration has to come with the regenerated reference (fork note 69).

Usage: crd-docs-check.py
Exit code: 0 in step, 1 the reference differs, 2 the generator failed.
"""

from __future__ import annotations

import subprocess
import sys

REFERENCE_FILES = ("docs/tenant_crd.adoc", "docs/policybinding_crd.adoc")


def regenerate() -> bool:
    result = subprocess.run(["make", "regen-crd-docs"], check=False)
    return result.returncode == 0


def differences() -> str:
    result = subprocess.run(
        ["git", "diff", "--", *REFERENCE_FILES],
        check=True,
        capture_output=True,
        text=True,
    )
    return result.stdout


def main() -> int:
    if not regenerate():
        print("make regen-crd-docs failed", file=sys.stderr)
        return 2
    diff = differences()
    if not diff:
        print("The CRD reference is in step with the API types.")
        return 0
    print(diff)
    print(
        "The CRD reference differs from what the API types generate: run "
        "`make regen-crd-docs` and commit " + " and ".join(REFERENCE_FILES) + ".",
        file=sys.stderr,
    )
    return 1


if __name__ == "__main__":
    sys.exit(main())
