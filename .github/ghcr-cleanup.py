#!/usr/bin/env python3
"""Delete the untagged versions of container packages that nothing uses.

For each package named on the command line (owned by --owner, on ghcr.io) a
version is deleted when all of these hold (fork note 68):

- it has no tag;
- no tagged version refers to it: the platform manifests and attestations of
  a tagged image index are untagged versions of their own, and they stay;
- it is older than --min-age-days, so that a push in progress, whose
  manifests exist before its tag does, is left alone.

Without --delete the script only reports what it would delete. If the
manifest of a tagged index cannot be read, nothing in that package is
deleted. The token (GITHUB_TOKEN) needs packages:write to delete.

Usage: ghcr-cleanup.py --owner OWNER [--delete] [--min-age-days N] PACKAGE...
Exit code: 0 done, 1 a package failed, 2 no token.
"""

from __future__ import annotations

import argparse
import base64
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone

API_URL = "https://api.github.com"
REGISTRY_URL = "https://ghcr.io"
PAGE_SIZE = 100

INDEX_TYPES = (
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
)
MANIFEST_ACCEPT = ", ".join(
    (
        *INDEX_TYPES,
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.v2+json",
    )
)


# --- HTTP ----------------------------------------------------------------


class HttpError(Exception):
    def __init__(self, method: str, url: str, status: int) -> None:
        super().__init__(f"{method} {url}: HTTP {status}")
        self.status = status


def http(method: str, url: str, headers: dict[str, str]) -> bytes:
    request = urllib.request.Request(url, method=method, headers=headers)
    try:
        with urllib.request.urlopen(request, timeout=60) as response:
            return response.read()
    except urllib.error.HTTPError as error:
        raise HttpError(method, url, error.code) from error


# --- package versions ----------------------------------------------------


@dataclass(frozen=True)
class PackageVersion:
    """One version of a container package: a manifest, by digest."""

    id: int
    digest: str
    tags: tuple[str, ...]
    created: datetime

    @property
    def tagged(self) -> bool:
        return bool(self.tags)


class GitHubPackages:
    """The two package REST operations the cleanup needs."""

    def __init__(self, api_url: str, owner: str, token: str) -> None:
        self.api_url = api_url
        self.owner = owner
        self.headers = {
            "Authorization": f"Bearer {token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
        }

    def versions(self, package: str) -> list[PackageVersion]:
        versions: list[PackageVersion] = []
        page = 1
        while True:
            url = f"{self._package_url(package)}/versions?per_page={PAGE_SIZE}&page={page}"
            batch = json.loads(http("GET", url, self.headers))
            versions.extend(self._version(item) for item in batch)
            if len(batch) < PAGE_SIZE:
                return versions
            page += 1

    def delete(self, package: str, version: PackageVersion) -> None:
        http("DELETE", f"{self._package_url(package)}/versions/{version.id}", self.headers)

    def _package_url(self, package: str) -> str:
        name = urllib.parse.quote(package, safe="")
        return f"{self.api_url}/users/{self.owner}/packages/container/{name}"

    @staticmethod
    def _version(item: dict) -> PackageVersion:
        return PackageVersion(
            id=item["id"],
            digest=item["name"],
            tags=tuple(item.get("metadata", {}).get("container", {}).get("tags", [])),
            created=datetime.fromisoformat(item["created_at"].replace("Z", "+00:00")),
        )


class Registry:
    """Reads manifests from the registry to find what a tagged index refers to."""

    def __init__(self, registry_url: str, owner: str, token: str) -> None:
        self.registry_url = registry_url
        self.owner = owner
        self.basic = base64.b64encode(f"token:{token}".encode()).decode()
        self.tokens: dict[str, str] = {}

    def referenced(self, package: str, digest: str) -> set[str]:
        """The digests an image index refers to, nested indexes included; empty for an image."""
        bearer = self._token(package)
        found: set[str] = set()
        pending = [digest]
        while pending:
            manifest = self._manifest(package, pending.pop(), bearer)
            if manifest.get("mediaType") not in INDEX_TYPES and "manifests" not in manifest:
                continue
            for child in manifest.get("manifests", []):
                if child["digest"] not in found:
                    found.add(child["digest"])
                    if child.get("mediaType") in INDEX_TYPES:
                        pending.append(child["digest"])
        return found

    def _token(self, package: str) -> str:
        if package not in self.tokens:
            self.tokens[package] = self._new_token(package)
        return self.tokens[package]

    def _new_token(self, package: str) -> str:
        scope = urllib.parse.quote(f"repository:{self.owner}/{package}:pull", safe="")
        url = f"{self.registry_url}/token?service=ghcr.io&scope={scope}"
        return json.loads(http("GET", url, {"Authorization": f"Basic {self.basic}"}))["token"]

    def _manifest(self, package: str, digest: str, bearer: str) -> dict:
        url = f"{self.registry_url}/v2/{self.owner}/{package}/manifests/{digest}"
        headers = {"Authorization": f"Bearer {bearer}", "Accept": MANIFEST_ACCEPT}
        return json.loads(http("GET", url, headers))


# --- the decision --------------------------------------------------------


def unused_versions(
    versions: list[PackageVersion], referenced: set[str], now: datetime, min_age: timedelta
) -> list[PackageVersion]:
    """The versions to delete: untagged, not referenced, older than min_age."""
    return [
        version
        for version in versions
        if not version.tagged and version.digest not in referenced and now - version.created >= min_age
    ]


@dataclass(frozen=True)
class PackageResult:
    package: str
    versions: int = 0
    tagged: int = 0
    unused: int = 0
    deleted: int = 0
    error: str | None = None

    @property
    def ok(self) -> bool:
        return self.error is None


class Cleanup:
    """Finds and, with delete set, deletes the unused versions of one package at a time."""

    def __init__(
        self, packages: GitHubPackages, registry: Registry, min_age: timedelta, delete: bool, now: datetime
    ) -> None:
        self.packages = packages
        self.registry = registry
        self.min_age = min_age
        self.delete = delete
        self.now = now

    def run(self, package: str) -> PackageResult:
        try:
            versions = self.packages.versions(package)
            tagged = [version for version in versions if version.tagged]
            referenced: set[str] = set()
            for version in tagged:
                referenced |= self.registry.referenced(package, version.digest)
        except (HttpError, OSError, KeyError, ValueError) as error:
            return PackageResult(package, error=f"not read, nothing deleted: {error}")

        unused = unused_versions(versions, referenced, self.now, self.min_age)
        action = "delete" if self.delete else "would delete"
        deleted = 0
        for version in unused:
            print(f"{package}: {action} {version.digest} (created {version.created:%Y-%m-%d})", flush=True)
            if not self.delete:
                continue
            try:
                self.packages.delete(package, version)
            except (HttpError, OSError) as error:
                return PackageResult(package, len(versions), len(tagged), len(unused), deleted, str(error))
            deleted += 1
        return PackageResult(package, len(versions), len(tagged), len(unused), deleted)


# --- report --------------------------------------------------------------


def report(results: list[PackageResult], delete: bool, min_age_days: int) -> None:
    on_github = os.environ.get("GITHUB_ACTIONS") == "true"
    for result in results:
        if not result.ok:
            message = f"{result.package}: {result.error}"
            if on_github:
                print(f"::error::{message}", flush=True)
            else:
                print(f"error: {message}", file=sys.stderr, flush=True)

    mode = "deleted" if delete else "dry run, nothing deleted"
    rows = [
        f"### Package cleanup ({mode}; untagged, unreferenced, older than {min_age_days} days)",
        "",
        "| Package | Versions | Tagged | Unused | Deleted | Result |",
        "|---|---|---|---|---|---|",
        *(
            f"| `{r.package}` | {r.versions} | {r.tagged} | {r.unused} | {r.deleted} | {'ok' if r.ok else r.error} |"
            for r in results
        ),
        "",
    ]
    text = "\n".join(rows)
    summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as summary:
            summary.write(text)
    print(text)


# --- main ----------------------------------------------------------------


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("packages", nargs="+", metavar="PACKAGE", help="package name, e.g. minio/operator")
    parser.add_argument("--owner", required=True, help="the user who owns the packages")
    parser.add_argument("--delete", action="store_true", help="delete; without it only report")
    parser.add_argument("--min-age-days", type=int, default=7, help="minimum age of a deleted version (default: 7)")
    parser.add_argument("--api-url", default=API_URL, help=argparse.SUPPRESS)
    parser.add_argument("--registry-url", default=REGISTRY_URL, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)

    token = os.environ.get("GITHUB_TOKEN", "")
    if not token:
        print("error: GITHUB_TOKEN is not set", file=sys.stderr)
        return 2

    cleanup = Cleanup(
        GitHubPackages(args.api_url, args.owner, token),
        Registry(args.registry_url, args.owner, token),
        timedelta(days=args.min_age_days),
        args.delete,
        datetime.now(timezone.utc),
    )
    results = [cleanup.run(package) for package in args.packages]
    report(results, args.delete, args.min_age_days)
    return 0 if all(result.ok for result in results) else 1


if __name__ == "__main__":
    sys.exit(main())
