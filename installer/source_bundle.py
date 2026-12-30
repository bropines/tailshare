"""Archive only committed project files and checksum-verified dependency sources."""
from pathlib import Path
import base64
import hashlib
import io
import json
import os
import subprocess
import sys
import tarfile
import tomllib

from check_licenses import ROOT, INVENTORY
from legal import NOTICES, DIGEST


def run(*cmd, cwd=ROOT):
    return subprocess.check_output(cmd, cwd=cwd).decode().strip()


def add(archive, name, data):
    info = tarfile.TarInfo("TailShare/" + name)
    info.size = len(data)
    archive.addfile(info, io.BytesIO(data))


def escape_path(value):
    # Go module proxy encodes uppercase ASCII letters with ! plus lowercase.
    return "".join("!" + c.lower() if "A" <= c <= "Z" else c for c in value)


def main(folder):
    if run("git", "status", "--porcelain"):
        raise SystemExit("Build from a clean checkout")
    revision = run("git", "rev-parse", "HEAD")
    tracked = subprocess.check_output(["git", "archive", "--prefix=TailShare/", revision], cwd=ROOT)
    notices = (folder / NOTICES).read_bytes()
    if hashlib.sha256(notices).hexdigest() != DIGEST:
        raise SystemExit("Unexpected notices")
    cargo = Path(os.environ.get("CARGO_HOME", Path.home() / ".cargo"))
    lock = tomllib.loads((ROOT / "rust-ui/Cargo.lock").read_text())
    hashes = {(p["name"], p["version"]): p["checksum"] for p in lock["package"] if "checksum" in p}
    desktop = ROOT / "desktop"
    go_sums = set((desktop / "go.sum").read_text().splitlines())
    optional = set()
    for folder_name in ("relay", "fuse", "cmd/tailshare-mcp", "transport/local"):
        sums = (ROOT / folder_name / "go.sum").read_text().splitlines()
        go_sums.update(sums)
        for line in sums:
            name, version, _ = line.split()
            if not version.endswith("/go.mod"):
                optional.add(f"{name}@{version}")
    # Offline resolution needs manifests beyond packages linked in the binary.
    registry = json.loads(run("cargo", "metadata", "--locked", "--format-version", "1",
                              "--filter-platform", "x86_64-pc-windows-gnu",
                              "--filter-platform", "x86_64-unknown-linux-gnu", cwd=ROOT / "rust-ui"))
    proxy = Path(run("go", "env", "GOMODCACHE", cwd=desktop)) / "cache/download"
    output = folder / "TailShare-Source.tar.gz"
    with tarfile.open(output, "x:gz", compresslevel=2) as archive:
        with tarfile.open(fileobj=io.BytesIO(tracked)) as src:
            for info in src:
                archive.addfile(info, src.extractfile(info) if info.isfile() else None)
        add(archive, "REVISION", (revision + "\n").encode())
        add(archive, "dist/" + NOTICES, notices)
        for package in registry["packages"]:
            if not package["source"]:
                continue
            name, version = package["name"], package["version"]
            filename = f"{name}-{version}.crate"
            path = next((cargo / "registry/cache").glob("index.crates.io-*/" + filename))
            data = path.read_bytes()
            if hashlib.sha256(data).hexdigest() != hashes[name, version]:
                raise ValueError(filename)
            add(archive, "dependencies/crates/" + filename, data)
        for entry in sorted(go_sums):
            name, version, checksum = entry.split()
            if not version.endswith("/go.mod"):
                continue
            path = escape_path(f"{name}/@v/{version.removesuffix('/go.mod')}.mod")
            data = (proxy / path).read_bytes()
            digest = hashlib.sha256(data).hexdigest() + "  go.mod\n"
            if "h1:" + base64.b64encode(hashlib.sha256(digest.encode()).digest()).decode() != checksum:
                raise ValueError(path)
            add(archive, "dependencies/go/" + path, data)
        for module in sorted(optional.union((INVENTORY / "go-modules.txt").read_text().splitlines())):
            meta = json.loads(run("go", "mod", "download", "-json", module, cwd=desktop))
            name, version = module.split("@")
            for suffix, key in (("", "Sum"), ("/go.mod", "GoModSum")):
                if f"{name} {version}{suffix} {meta[key]}" not in go_sums:
                    raise ValueError(module)
            for ext, key in (("zip", "Zip"), ("info", "Info")):
                add(archive, escape_path(f"dependencies/go/{name}/@v/{version}.{ext}"), Path(meta[key]).read_bytes())
    print(output)


if __name__ == "__main__":
    main(Path(sys.argv[1]))
