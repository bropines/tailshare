"""Package a locally built Full SDK and its CLI with their exact Go dependency notices."""
# SPDX-License-Identifier: BSD-3-Clause
import argparse
import json
from pathlib import Path
import re
import subprocess
import tempfile
from zipfile import ZipFile, ZIP_DEFLATED

import legal

ROOT = legal.ROOT
BASE = "github.com/bropines/tailshare"
LOCAL = {BASE + suffix for suffix in ("", "/transport/local", "/transport/tsnet")}
LIB = BASE + "/bindings/c/embedded"
CLI = BASE + "/transport/tsnet/cmd/tailshare-tsnet"
NOTICE = re.compile(r"^(license|licence|copying|notice|copyright|patents|authors)([._-].*)?$", re.I)


def go(*args):
    return subprocess.check_output(["go", *args], cwd=ROOT, text=True).strip()


def inventory(info, expected, version):
    settings = {s["Key"]: s["Value"] for s in info["Settings"]}
    tags = settings.get("-tags", "").split(",")
    if (info["Path"] != expected or info["GoVersion"] != version
            or "ts_omit_logtail" not in tags or "tailshare_quic" in tags
            or (expected == LIB and settings.get("-buildmode") != "c-shared")):
        raise ValueError(f"Unexpected Full binary, build tags or toolchain for {expected}")
    deps = {}
    for dep in info["Deps"]:
        if dep["Path"] in LOCAL:
            continue
        if "Replace" in dep or not dep.get("Sum") or not dep["Version"].startswith("v"):
            raise ValueError(f"Unverified dependency {dep['Path']}")
        deps[dep["Path"] + "@" + dep["Version"]] = dep["Sum"]
    if not any(k.startswith("tailscale.com@") for k in deps):
        raise ValueError("Missing embedded Tailscale")
    return (settings["GOOS"], settings["GOARCH"]), deps


def notices(folder):
    files = {}
    for path in folder.rglob("*"):
        if (NOTICE.match(path.name) and path.suffix.lower() not in {".go", ".py", ".sh", ".rs"}
                and path.is_file() and not path.is_symlink() and path.stat().st_size):
            files[path.relative_to(folder).as_posix()] = path.read_bytes()
    if not any("/" not in name and name.lower().startswith(("license", "licence", "copying"))
               and data.strip() for name, data in files.items()):
        raise ValueError(f"Missing module license in {folder.name}")
    return files


def package(lib, cli, dest):
    version = go("env", "GOVERSION")
    goroot = Path(go("env", "GOROOT"))
    modules = {}
    target = None
    for binary, expected in ((lib, LIB), (cli, CLI)):
        arch, deps = inventory(json.loads(go("version", "-m", "-json", str(binary.resolve()))),
                               expected, version)
        if target and target != arch:
            raise ValueError("Mismatched Full targets")
        target = arch
        for key, digest in deps.items():
            if modules.setdefault(key, digest) != digest:
                raise ValueError(f"Conflicting checksum for {key}")
    docs = {name: (ROOT / name).read_bytes() for name in legal.DOCS}
    for name in ("transport/tsnet/README.md", "bindings/c/embedded/tailshare_engine.h",
                 "docs/embedded-rc2.md", "docs/embedded-languages.md", "docs/embedded-drive.md",
                 "docs/embedded.md"):
        docs[name] = (ROOT / name).read_bytes()
    for name in ("LICENSE", "PATENTS"):
        docs["go/runtime/" + name] = (goroot / name).read_bytes()
    for key, digest in sorted(modules.items()):
        mod = json.loads(go("mod", "download", "-json", key))
        if mod["Sum"] != digest or mod["Path"] + "@" + mod["Version"] != key:
            raise ValueError(f"Module does not match binary: {key}")
        for name, data in notices(Path(mod["Dir"])).items():
            docs[f"go/{key}/{name}"] = data
    docs["go/modules.txt"] = ("\n".join([version] + [
        f"{key} {modules[key]}" for key in sorted(modules)]) + "\n").encode()
    files = (lib, cli, lib.with_suffix(".h"))
    if (len({p.name.lower() for p in files}) != len(files)
            or dest.resolve() in {p.resolve() for p in files}
            or dest.suffix != ".zip"):
        raise ValueError("Invalid archive or duplicate names")
    with tempfile.TemporaryDirectory(dir=dest.parent) as tmp:
        path = Path(tmp) / "bundle.zip"
        with ZipFile(path, "w", ZIP_DEFLATED) as out:
            for file in files:
                out.write(file, file.name)
            for name, data in sorted(docs.items()):
                out.writestr("notices/" + name, data)
        with ZipFile(path) as check:
            if check.testzip() or len(set(check.namelist())) != len(files) + len(docs):
                raise ValueError("Incomplete Full bundle")
        path.replace(dest)
    print(f"{target[0]}-{target[1]}: {len(modules)} modules, {len(docs)} documents")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("library", "cli", "destination"):
        parser.add_argument(arg, type=Path)
    args = parser.parse_args()
    package(args.library, args.cli, args.destination)
