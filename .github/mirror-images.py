#!/usr/bin/env python3
"""Copy the Docker Hub images the CI needs to the ghcr mirror and check them.

Reads ``.github/mirror-images.txt`` (fork note 67): one image per line,
``<Docker Hub path>:<tag>@<digest>``. Each image is copied by digest with
``crane copy`` to ``ghcr.io/aursu/mirror/<path>:<tag>``; the copy passes when
the mirror serves the listed digest for that tag.

Every line is tried, a failed one does not stop the others; the exit code is 1
when any line failed. On GitHub Actions a failure is an annotation on its line
of the list, and the step summary gets a table of the images.

Usage: mirror-images.py [--list FILE] [--mirror REGISTRY/PREFIX] [--crane PATH]
Exit code: 0 all copied, 1 a line failed, 2 crane not found.
"""

from __future__ import annotations

import argparse
import os
import re
import shutil
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path

SOURCE_REGISTRY = "docker.io"
DEFAULT_MIRROR = "ghcr.io/aursu/mirror"
DEFAULT_LIST = Path(__file__).with_name("mirror-images.txt")

LINE_FORMAT = "<path>:<tag>@<digest>"
LINE_PATTERN = re.compile(r"(?P<path>[a-z0-9._/-]+):(?P<tag>[A-Za-z0-9._-]+)@(?P<digest>sha256:[0-9a-f]{64})")


# --- the list ------------------------------------------------------------


@dataclass(frozen=True)
class MirrorImage:
    """One line of the list: a Docker Hub image pinned by digest."""

    path: str
    tag: str
    digest: str
    line: int

    @property
    def name(self) -> str:
        return f"{self.path}:{self.tag}"

    @property
    def source(self) -> str:
        return f"{SOURCE_REGISTRY}/{self.path}@{self.digest}"

    def target(self, mirror: str) -> str:
        return f"{mirror}/{self.path}:{self.tag}"


@dataclass(frozen=True)
class ListError:
    """A line of the list that is not an image."""

    line: int
    text: str

    @property
    def message(self) -> str:
        return f"not {LINE_FORMAT}: {self.text}"


def parse_list(text: str) -> tuple[list[MirrorImage], list[ListError]]:
    """Return the images of the list and its malformed lines.

    Blank lines and lines starting with ``#`` are skipped.
    """
    images: list[MirrorImage] = []
    errors: list[ListError] = []
    for number, raw in enumerate(text.splitlines(), start=1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        match = LINE_PATTERN.fullmatch(line)
        if match is None:
            errors.append(ListError(number, line))
            continue
        images.append(MirrorImage(line=number, **match.groupdict()))
    return images, errors


# --- crane ---------------------------------------------------------------


class CraneError(Exception):
    pass


class Crane:
    """The two crane operations the mirror needs."""

    def __init__(self, binary: str = "crane") -> None:
        self.binary = binary

    def available(self) -> bool:
        return shutil.which(self.binary) is not None

    def copy(self, source: str, target: str) -> None:
        """Copy an image with all its platforms; the digest is kept."""
        self._run("copy", source, target)

    def digest(self, reference: str) -> str:
        """The digest the registry serves for a reference."""
        return self._run("digest", reference, capture=True).strip()

    def _run(self, *args: str, capture: bool = False) -> str:
        command = [self.binary, *args]
        try:
            done = subprocess.run(command, check=False, text=True, stdout=subprocess.PIPE if capture else None)
        except FileNotFoundError as error:
            raise CraneError(f"{self.binary} not found") from error
        if done.returncode != 0:
            raise CraneError(f"crane {args[0]} failed (exit {done.returncode})")
        return done.stdout or ""


# --- one image -----------------------------------------------------------


@dataclass(frozen=True)
class Result:
    image: MirrorImage
    target: str
    error: str | None = None

    @property
    def ok(self) -> bool:
        return self.error is None


def mirror_image(crane: Crane, image: MirrorImage, mirror: str) -> Result:
    """Copy one image to the mirror and check the digest the mirror serves."""
    target = image.target(mirror)
    print(f"{image.source} -> {target}", flush=True)
    try:
        crane.copy(image.source, target)
        served = crane.digest(target)
    except CraneError as error:
        return Result(image, target, str(error))
    if served != image.digest:
        return Result(image, target, f"{target} is {served}, expected {image.digest}")
    return Result(image, target)


# --- report --------------------------------------------------------------


class Report:
    """Errors as GitHub annotations on the list, and the step summary."""

    def __init__(self, list_path: Path) -> None:
        self.list_path = list_path
        self.on_github = os.environ.get("GITHUB_ACTIONS") == "true"

    def error(self, line: int, message: str) -> None:
        location = os.path.relpath(self.list_path)
        if self.on_github:
            print(f"::error file={location},line={line}::{message}", flush=True)
        else:
            print(f"error: {location}:{line}: {message}", file=sys.stderr, flush=True)

    def summary(self, results: list[Result], list_errors: list[ListError]) -> None:
        rows = [
            "| Image | Digest | Result |",
            "|---|---|---|",
            *(f"| `{r.image.name}` | `{r.image.digest[:19]}…` | {'copied' if r.ok else r.error} |" for r in results),
            *(f"| line {e.line} | | {e.message} |" for e in list_errors),
        ]
        copied = sum(r.ok for r in results)
        text = "\n".join([f"### Mirror: {copied} of {len(results) + len(list_errors)} copied", "", *rows, ""])
        summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
        if summary_path:
            with open(summary_path, "a", encoding="utf-8") as summary:
                summary.write(text)
        else:
            print(text)


# --- main ----------------------------------------------------------------


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--list", type=Path, default=DEFAULT_LIST, help="the image list (default: %(default)s)")
    parser.add_argument("--mirror", default=DEFAULT_MIRROR, help="registry and prefix (default: %(default)s)")
    parser.add_argument("--crane", default="crane", help="the crane binary (default: %(default)s)")
    args = parser.parse_args(argv)

    report = Report(args.list)
    images, list_errors = parse_list(args.list.read_text(encoding="utf-8"))
    for list_error in list_errors:
        report.error(list_error.line, list_error.message)

    crane = Crane(args.crane)
    if not crane.available():
        print(f"error: {args.crane} not found", file=sys.stderr)
        return 2

    results: list[Result] = []
    for image in images:
        result = mirror_image(crane, image, args.mirror)
        if not result.ok:
            report.error(image.line, result.error)
        results.append(result)

    report.summary(results, list_errors)
    return 0 if not list_errors and all(r.ok for r in results) else 1


if __name__ == "__main__":
    sys.exit(main())
