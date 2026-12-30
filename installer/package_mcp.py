#!/usr/bin/env python3
"""Build optional, independent MCP proxy archives without any profile or private key."""
import argparse
from hashlib import sha256
import os
from pathlib import Path
import subprocess
import tempfile
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

ROOT = Path(__file__).resolve().parents[1]
MODULE = ROOT / 'cmd/tailshare-mcp'
TARGETS = tuple(f'{system}-{arch}' for system in ('windows', 'linux', 'darwin')
                for arch in ('amd64', 'arm64'))


def package(target, folder):
    if target not in TARGETS:
        raise ValueError('unsupported platform')
    system, arch = target.split('-')
    binary = 'tailshare-mcp' + ('.exe' if system == 'windows' else '')
    output = folder / f'TailShare-MCP-{target}.zip'
    env = dict(os.environ, GOOS=system, GOARCH=arch, CGO_ENABLED='0', GOWORK='off')
    goroot = Path(subprocess.check_output(['go', 'env', 'GOROOT'], cwd=MODULE,
                                        text=True, env=env).strip())
    with tempfile.TemporaryDirectory() as work:
        exe = Path(work) / binary
        subprocess.run(['go', 'build', '-mod=readonly', '-trimpath', '-ldflags=-s -w',
                        '-o', exe, '.'], cwd=MODULE, env=env, check=True)
        files = {
            binary: exe.read_bytes(),
            'README.md': (MODULE / 'README.md').read_bytes(),
            'LICENSE': (ROOT / 'LICENSES/BSD-3-Clause.txt').read_bytes(),
            'NOTICE': (ROOT / 'transport/local/NOTICE').read_bytes(),
            'Go-LICENSE': (goroot / 'LICENSE').read_bytes(),
            'Go-PATENTS': (goroot / 'PATENTS').read_bytes(),
        }
        with ZipFile(output, 'x') as out:
            for name, data in files.items():
                entry = ZipInfo(name)
                entry.create_system = 3
                entry.external_attr = (0o100755 if name == binary else 0o100644) << 16
                out.writestr(entry, data, compress_type=ZIP_DEFLATED)
        with ZipFile(output) as archive:
            if archive.testzip() or archive.namelist() != list(files):
                raise ValueError('corrupt MCP archive')
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', type=Path)
    parser.add_argument('--target', choices=TARGETS, action='append')
    args = parser.parse_args()
    args.directory.mkdir(parents=True, exist_ok=True)
    spec = args.directory / 'SHA256SUMS.mcp'
    if spec.exists() or spec.is_symlink():
        parser.error('use a fresh output directory')
    rows = []
    for target in args.target or TARGETS:
        archive = package(target, args.directory)
        rows.append(f'{sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n')
        print(archive, flush=True)
    with spec.open('x', encoding='ascii', newline='\n') as stream:
        stream.writelines(rows)


if __name__ == '__main__':
    main()
