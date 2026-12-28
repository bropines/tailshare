"""Archive only committed project files and checksum-verified dependency sources."""
from pathlib import Path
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
    output = folder / "TailShare-Source.tar.gz"
    with tarfile.open(output, "x:gz", compresslevel=2) as archive:
        with tarfile.open(fileobj=io.BytesIO(tracked)) as src:
            for info in src:
                archive.addfile(info, src.extractfile(info) if info.isfile() else None)
        add(archive, "REVISION", (revision + "\n").encode())
        add(archive, "dist/" + NOTICES, notices)
        for line in (INVENTORY / "rust-windows.txt").read_text().splitlines():
            name, version, _ = line.split(maxsplit=2)
            version = version.removeprefix("v")
            filename = f"{name}-{version}.crate"
            path = next((cargo / "registry/cache").glob("index.crates.io-*/" + filename))
            data = path.read_bytes()
            if hashlib.sha256(data).hexdigest() != hashes[name, version]:
                raise ValueError(filename)
            add(archive, "dependencies/crates/" + filename, data)
        for module in (INVENTORY / "go-modules.txt").read_text().splitlines():
            meta = json.loads(run("go", "mod", "download", "-json", module, cwd=desktop))
            name, version = module.split("@")
            for suffix, key in (("", "Sum"), ("/go.mod", "GoModSum")):
                if f"{name} {version}{suffix} {meta[key]}" not in go_sums:
                    raise ValueError(module)
            for ext, key in (("zip", "Zip"), ("mod", "GoMod"), ("info", "Info")):
                add(archive, f"dependencies/go/{name}/@v/{version}.{ext}", Path(meta[key]).read_bytes())
    print(output)


if __name__ == "__main__":
    main(Path(sys.argv[1]))
