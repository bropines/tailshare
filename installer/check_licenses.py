"""Verify the documented build graph and optionally check release notice coverage."""
import argparse
import os
from pathlib import Path
import subprocess
from zipfile import ZipFile

ROOT = Path(__file__).resolve().parents[1]
INVENTORY = ROOT / "docs" / "dependencies"
EGUI = {"ecolor", "eframe", "egui", "egui-winit", "egui_glow", "emath", "epaint"}


def lines(folder, *cmd, **env):
    return subprocess.check_output(cmd, cwd=ROOT / folder, env={**os.environ, **env},
                                   text=True).splitlines()


def modules():
    result = set()
    for system, arch in (("windows", "amd64"), ("linux", "amd64"),
                         ("darwin", "amd64"), ("darwin", "arm64")):
        deps = lines("desktop", "go", "list", "-mod=readonly", "-deps", "-f",
                     "{{with .Module}}{{.Path}}@{{.Version}}{{end}}", ".",
                     GOOS=system, GOARCH=arch, CGO_ENABLED="0", GOWORK="off")
        result.update(deps)
    result -= {
        "", "github.com/bropines/tailshare/desktop@",
        "github.com/bropines/tailshare@v0.3.7",
        "github.com/bropines/tailshare/relay@v0.0.0",
        "github.com/bropines/tailshare/transport/quic@v0.0.0",
        "github.com/bropines/tailshare/transport/local@v0.0.0",
    }
    return result


def crates(edges):
    deps = lines("rust-ui", "cargo", "tree", "--locked", "--target",
                 "x86_64-pc-windows-gnu", "--edges", edges, "--prefix", "none",
                 "--format", "{p} {l}")
    result = {line.removesuffix(" (*)") for line in deps if not line.startswith("tailshare-ui ")}
    if not result or any(len(line.split()) < 3 or " (/" in line for line in result):
        raise SystemExit("Check Rust package paths and license declarations")
    return result


def check_archive(path, go, rust):
    with ZipFile(path) as archive:
        files = {f.filename for f in archive.infolist() if f.file_size}
        indexed = set(archive.read("Rust-crates.txt").decode().splitlines())
        missing = rust - indexed
        if "go/runtime/LICENSE" not in files:
            missing.add("Go runtime")
        for module in go:
            if not any(f.startswith(f"go/{module}/") and
                       Path(f).name.lower().startswith(("license", "copying"))
                       and not f.endswith(".go") for f in files):
                missing.add(module)
        for package in rust:
            name, version, _ = package.split(maxsplit=2)
            group = "egui" if name in EGUI else name
            prefixes = (f"rust/{name}-{version[1:]}/", f"rust/{group}/")
            if not any(f.startswith(prefixes) for f in files):
                missing.add(package)
        if missing:
            raise SystemExit("Missing notices or index entries:\n" + "\n".join(sorted(missing)))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path)
    parser.add_argument("--write", action="store_true")
    args = parser.parse_args()
    go, rust, normal = modules(), crates("normal,build"), crates("normal")
    for filename, rows in (("go-modules.txt", go), ("rust-windows.txt", rust)):
        path = INVENTORY / filename
        if args.write:
            path.write_text("\n".join(sorted(rows)) + "\n", encoding="utf-8")
        elif set(path.read_text(encoding="utf-8").splitlines()) != rows:
            raise SystemExit(f"Review changes and regenerate {filename} with --write")
    if args.archive:
        check_archive(args.archive, go, normal)
    print(f"{len(go)} Go modules, {len(normal)} Rust dependencies, "
          f"{len(rust - normal)} additional Rust build dependencies")


if __name__ == "__main__":
    main()
