#!/usr/bin/env python3
"""Builds the documentation website from docs/ into website/build/site.

The Markdown files stay as they are, so that they also work on GitHub. This only
- puts an introduction above the front page, in place of the one in docs/README.md,
- leads links from docs/ to other files of the repository to GitHub,
- lets the generator fail on links and anchors that don't exist,
- serves the diagram library from the site itself, at a fixed version.
"""

import hashlib
import io
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tarfile
import tomllib
import urllib.request

MERMAID = "12.4.1"
MERMAID_SHA256 = "451500a73f3f24f6c973ba489dd12cdefa393511d14c3425037b5ba022a34dd6"  # of the package in the npm registry

REPO = "https://github.com/Ken501/proxmox-operator"
BASE = "/proxmox-operator/"  # the path in site_url

here = pathlib.Path(__file__).resolve().parent
root = here.parent
build = here / "build"
LINK = re.compile(r"(\]\()([^)\s]+)(\))")
FRONT = "## Where to start\n"  # where docs/README.md goes on below the introduction
FENCE = re.compile(r"^ *(```|~~~)")


def outside(page, link):
    """Returns the address on GitHub of a link that leaves docs/, the link itself otherwise."""
    path, _, anchor = link.partition("#")
    if not path or "://" in path or path.startswith("mailto:"):
        return link
    target = pathlib.Path(os.path.normpath(page.parent / path))
    if target.is_relative_to(root / "docs"):
        return link
    if not target.is_relative_to(root) or not target.exists():
        sys.exit(f"{page.relative_to(root)}: {link} doesn't exist")
    kind = "tree" if target.is_dir() else "blob"
    return f"{REPO}/{kind}/main/{target.relative_to(root).as_posix()}" + (f"#{anchor}" if anchor else "")


def convert(page):
    lines, code = [], False
    for line in page.read_text(encoding="utf-8").splitlines(keepends=True):
        if FENCE.match(line):
            code = not code
        elif not code:
            line = LINK.sub(lambda m: m[1] + outside(page, m[2]) + m[3], line)
        lines.append(line)
    return "".join(lines)


def listed(nav):
    for entry in nav:
        for page in entry.values():
            yield from [page] if isinstance(page, str) else listed(page)


def mermaid():
    url = f"https://registry.npmjs.org/mermaid/-/mermaid-{MERMAID}.tgz"
    with urllib.request.urlopen(url, timeout=60) as response:
        package = response.read()
    if hashlib.sha256(package).hexdigest() != MERMAID_SHA256:
        sys.exit(f"{url} doesn't have the expected checksum")
    with tarfile.open(fileobj=io.BytesIO(package)) as tar:
        return tar.extractfile("package/dist/mermaid.min.js").read()


def main():
    shutil.rmtree(build, ignore_errors=True)
    shutil.copytree(root / "docs", build / "docs")
    shutil.copytree(here / "assets", build / "docs" / "assets")
    shutil.copytree(here / "overrides", build / "overrides")
    shutil.copy(here / "zensical.toml", build)
    pages = {p.relative_to(root / "docs").as_posix() for p in (root / "docs").rglob("*.md")}
    menu = set(listed(tomllib.loads((here / "zensical.toml").read_text(encoding="utf-8"))["project"]["nav"]))
    if pages != menu:
        sys.exit(f"The menu in website/zensical.toml and docs/ differ: {', '.join(sorted(pages ^ menu))}")
    for page in pages:
        text = convert(root / "docs" / page)
        if page == "README.md":
            if FRONT not in text:
                sys.exit(f"docs/README.md has no heading {FRONT.strip()!r}, which build.py looks for")
            text = "---\ntemplate: home.html\n---\n\n" + text[text.index(FRONT):]
        (build / "docs" / page).write_text(text, encoding="utf-8")

    if subprocess.run(["zensical", "build", "--strict"], cwd=build).returncode:
        sys.exit("The website has problems; see above.")

    site = build / "site"
    name = f"assets/javascripts/mermaid-{MERMAID}.min.js"
    (site / name).write_bytes(mermaid())
    changed = 0
    for script in (site / "assets/javascripts").glob("bundle.*.js"):
        text, n = re.subn(r"https://unpkg\.com/mermaid@[^\"']+", BASE + name, script.read_text(encoding="utf-8"))
        script.write_text(text, encoding="utf-8")
        changed += n
    if changed != 1:
        sys.exit(f"The theme loads the diagram library in {changed} places instead of 1; look at build.py.")
    print(f"Built {len(list(site.rglob('*.html')))} pages in {site}")


if __name__ == "__main__":
    main()
