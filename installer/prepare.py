#!/usr/bin/env python3
"""Generate immutable version URLs and hash-pinned bootstraps after signing."""
import argparse
import hashlib
import io
from pathlib import Path
import re
from zipfile import ZipFile

import legal

FILES = {
    'SOURCE': 'TailShare-Source.tar.gz',
    'PORTABLE': 'TailShare-Portable-x64.zip',
    'NOTICES': 'THIRD-PARTY-NOTICES.zip',
    'WINDOWS': 'TailShare-Setup-x64.exe',
    'LINUX': 'tailshare-linux-amd64-gnome.tar.gz',
    'ARM64': 'TailShare-macOS-arm64.zip',
    'INTEL': 'TailShare-macOS-x86_64.zip',
}


def digest(path):
    with path.open('rb') as f:
        sha = hashlib.sha256()
        for block in iter(lambda: f.read(1024 * 1024), b''):
            sha.update(block)
        return sha.hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('tag')
    parser.add_argument('directory', type=Path)
    parser.add_argument('--partial', action='store_true', help='local testing only')
    args = parser.parse_args()
    if not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?', args.tag):
        parser.error('expected vX.Y.Z or vX.Y.Z-rc.N')
    if not args.partial:
        from check_version import check_tag
        try:
            check_tag(args.tag)
        except ValueError as exc:
            parser.error(str(exc))
    root = args.directory
    source = Path(__file__).resolve().parent
    if root.resolve() == source:
        parser.error('refusing to overwrite installer templates')
    hashes = {}
    for key, name in FILES.items():
        p = root / name
        if not p.is_file() and args.partial:
            continue
        if not p.is_file() or p.is_symlink() or not p.stat().st_size:
            parser.error(f'missing or invalid asset: {name}')
        hashes[name] = digest(p)
    if FILES['NOTICES'] in hashes and hashes[FILES['NOTICES']] != legal.DIGEST:
        parser.error('unexpected dependency notices archive')
    if not hashes:
        parser.error('no assets')
    payload = {}
    if FILES['PORTABLE'] in hashes:
        # The portable archive and Setup use the same verified executables.
        with ZipFile(root / FILES['PORTABLE']) as archive:
            legal.verify(io.BytesIO(archive.read(legal.NAME)))
            for name in ('tailshare.exe', 'tailshare-ui.exe', 'TailShare-Legal.zip'):
                payload[name] = hashlib.sha256(archive.read(name)).hexdigest()
        payload['TailShare.ico'] = digest(source / 'TailShare.ico')
    for template in ('install.sh', 'install.ps1'):
        content = (source / template).read_text().replace('@TAG@', args.tag)
        for key, name in FILES.items():
            content = content.replace('@' + key + '@', hashes.get(name, 'unavailable'))
        content = content.replace('@PAYLOAD@', '\n'.join(
            f"    '{name}' = '{sha}'" for name, sha in payload.items()))
        path = root / template
        path.write_text(content, encoding='utf-8', newline='\n')
        hashes[template] = digest(path)
    (root / 'SHA256SUMS.install').write_text(''.join(
        f'{sha}  {name}\n' for name, sha in sorted(hashes.items())), newline='\n')


if __name__ == '__main__':
    main()
