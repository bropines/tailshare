#!/usr/bin/env python3
"""Check release version metadata before building signed artifacts."""
from pathlib import Path
import plistlib
import re
import sys
import tomllib

ROOT = Path(__file__).resolve().parents[1]
VERSION = re.compile(r'(\d+\.\d+\.\d+)(?:-(dev|beta|rc)\.(\d+))?', re.ASCII)


def check_tag(expected=None, root=ROOT):
    def text(name):
        return (root / name).read_text(encoding="utf-8")

    def require(path, value):
        if value not in text(path):
            raise ValueError(f"{path} lacks {value!r}")

    def check(path, actual, wanted):
        if actual != wanted:
            raise ValueError(f"{path} has {actual!r}, expected {wanted!r}")

    version = text("SOURCE.txt").split()[1]
    match = VERSION.fullmatch(version)
    if not match:
        raise ValueError("Invalid SOURCE.txt version")
    tag = "v" + version
    if expected is not None:
        check("requested tag", expected, tag)
    numeric, stage, number = match.groups()
    for path in ("rust-ui", "bindings/c/embedded/rust"):
        package = tomllib.loads(text(path + "/Cargo.toml"))["package"]
        check(path, package["version"], version)
        locked = tomllib.loads(text(path + "/Cargo.lock"))["package"]
        check(path + "/Cargo.lock", [p["version"] for p in locked if p["name"] == package["name"]], [version])
    py = numeric + ({'dev': '.dev', 'beta': 'b', 'rc': 'rc'}[stage] + number if stage else '')
    project = "bindings/c/embedded/python/pyproject.toml"
    check(project, tomllib.loads(text(project))["project"]["version"], py)
    require("bindings/c/embedded/dotnet/Directory.Build.props", f"<Version>{version}</Version>")
    require("android/app/build.gradle.kts", f'versionName = "{version}"')
    require("android/app/src/main/java/io/github/bropines/tailshare/MainActivity.kt", f"TailShare {version} ·")
    require("desktop/main.go", f"TailShare {version} %s")
    require("desktop/webui/index.html", f"TailShare {version} ·")
    require("mcp/server.go", f'"version": "{version}"')
    builds = []
    for path in ("macos/Info.plist", "macos/ShareExtension/Info.plist"):
        info = plistlib.loads((root / path).read_bytes())
        check(path, info["CFBundleShortVersionString"], numeric)
        builds.append(info["CFBundleVersion"])
    check("macOS extension build", builds[1], builds[0])
    return tag


if __name__ == "__main__":
    if len(sys.argv) > 2:
        sys.exit("usage: check_version.py [vX.Y.Z[-beta.N]]")
    try:
        print(check_tag(*sys.argv[1:]))
    except ValueError as exc:
        sys.exit(str(exc))
