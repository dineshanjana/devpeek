#!/usr/bin/env python3
"""Build the npm packages for a Devpeek release.

    python3 npm/package.py --version 1.0.0 --dist dist --out npm-out

--dist holds the GoReleaser archives (devpeek_<version>_<os>_<arch>.tar.gz or
.zip). The script writes one tarball per package to --out:

    @devpeek/cli            launcher (bin/devpeek.js), depends on the six below
    @devpeek/<os>-<arch>    one prebuilt binary each (npm installs only the
                            one matching the user's system)

Tarballs are built here rather than with `npm pack` so the binaries keep their
executable bit even when packaging on Windows. Publish each with
`npm publish <file>.tgz --access public`, platform packages first.
"""

import argparse
import gzip
import io
import json
import os
import sys
import tarfile
import zipfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
HERE = os.path.dirname(os.path.abspath(__file__))

# npm package suffix -> (GoReleaser os, GoReleaser arch, npm "os", npm "cpu")
PLATFORMS = {
    "windows-x64": ("windows", "amd64", "win32", "x64"),
    "windows-arm64": ("windows", "arm64", "win32", "arm64"),
    "darwin-x64": ("darwin", "amd64", "darwin", "x64"),
    "darwin-arm64": ("darwin", "arm64", "darwin", "arm64"),
    "linux-x64": ("linux", "amd64", "linux", "x64"),
    "linux-arm64": ("linux", "arm64", "linux", "arm64"),
}

COMMON = {
    "license": "MIT",
    "author": "dineshanjana",
    "homepage": "https://github.com/dineshanjana/devpeek#readme",
    "repository": {"type": "git", "url": "git+https://github.com/dineshanjana/devpeek.git"},
    "bugs": {"url": "https://github.com/dineshanjana/devpeek/issues"},
}

MTIME = 499162500  # 1985-10-26, the fixed date npm itself uses


def read(path):
    with open(path, "rb") as f:
        return f.read()


def binary_from_archive(dist, version, goos, goarch):
    name = "devpeek.exe" if goos == "windows" else "devpeek"
    if goos == "windows":
        path = os.path.join(dist, f"devpeek_{version}_{goos}_{goarch}.zip")
        with zipfile.ZipFile(path) as z:
            return z.read(name)
    path = os.path.join(dist, f"devpeek_{version}_{goos}_{goarch}.tar.gz")
    with tarfile.open(path, "r:gz") as t:
        f = t.extractfile(t.getmember(name))
        return f.read()


def write_tgz(out, files):
    """files: list of (path inside package, bytes, executable)."""
    buf = io.BytesIO()
    with gzip.GzipFile(fileobj=buf, mode="wb", mtime=MTIME) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.USTAR_FORMAT) as tar:
            for path, data, executable in files:
                info = tarfile.TarInfo("package/" + path)
                info.size = len(data)
                info.mode = 0o755 if executable else 0o644
                info.mtime = MTIME
                tar.addfile(info, io.BytesIO(data))
    with open(out, "wb") as f:
        f.write(buf.getvalue())


def manifest(**fields):
    m = dict(fields)
    m.update(COMMON)
    return (json.dumps(m, indent=2) + "\n").encode()


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    p.add_argument("--version", required=True, help="release version without the v, e.g. 1.0.0")
    p.add_argument("--dist", required=True, help="folder with the GoReleaser archives")
    p.add_argument("--out", required=True, help="folder for the .tgz files")
    a = p.parse_args()
    version = a.version.lstrip("v")
    os.makedirs(a.out, exist_ok=True)
    license_text = read(os.path.join(ROOT, "LICENSE"))
    written = []

    for suffix, (goos, goarch, npm_os, npm_cpu) in PLATFORMS.items():
        name = f"@devpeek/{suffix}"
        exe = "devpeek.exe" if goos == "windows" else "devpeek"
        data = binary_from_archive(a.dist, version, goos, goarch)
        readme = (f"# {name}\n\nThe prebuilt `devpeek` binary for {npm_os} {npm_cpu}. "
                  "Don't install this directly; install [`@devpeek/cli`]"
                  "(https://www.npmjs.com/package/@devpeek/cli).\n").encode()
        files = [
            ("package.json", manifest(
                name=name, version=version,
                description=f"The devpeek binary for {npm_os} {npm_cpu}. Install @devpeek/cli instead.",
                os=[npm_os], cpu=[npm_cpu], files=["bin/"], preferUnplugged=True), False),
            ("README.md", readme, False),
            ("LICENSE", license_text, False),
            (f"bin/{exe}", data, True),
        ]
        out = os.path.join(a.out, f"devpeek-{suffix}-{version}.tgz")
        write_tgz(out, files)
        written.append(out)

    cli = os.path.join(HERE, "cli")
    files = [
        ("package.json", manifest(
            name="@devpeek/cli", version=version,
            description="See what your running web app did (requests, errors, clicks, backend logs) "
                        "from the terminal or your AI coding agent over MCP.",
            keywords=["devtools", "network", "mcp", "chrome-devtools-protocol", "debugging",
                      "ai-agents", "claude-code", "react", "nextjs", "golang"],
            bin={"devpeek": "bin/devpeek.js"},
            files=["bin/"],
            engines={"node": ">=16"},
            optionalDependencies={f"@devpeek/{s}": version for s in PLATFORMS}), False),
        ("README.md", read(os.path.join(cli, "README.md")), False),
        ("LICENSE", license_text, False),
        ("bin/devpeek.js", read(os.path.join(cli, "bin", "devpeek.js")).replace(b"\r\n", b"\n"), True),
    ]
    out = os.path.join(a.out, f"devpeek-cli-{version}.tgz")
    write_tgz(out, files)
    written.append(out)

    for w in written:
        print(w)


if __name__ == "__main__":
    sys.exit(main())
