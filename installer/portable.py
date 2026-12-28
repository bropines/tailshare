#!/usr/bin/env python3
"""Package the verified Windows setup inputs for direct extraction."""
import argparse
import legal
from hashlib import sha256
from pathlib import Path
from zipfile import ZipFile, ZIP_DEFLATED

EXES = {'tailshare.exe', 'tailshare-ui.exe'}


def package(dist, release):
    source = dist / 'TailShare-windows-amd64.zip'
    manifest = (dist / 'SHA256SUMS.windows').read_text().split()
    if manifest != [sha256(source.read_bytes()).hexdigest(), source.name]:
        raise ValueError('Windows build checksum mismatch')
    with ZipFile(source) as archive:
        if len(archive.infolist()) != len(EXES) or set(archive.namelist()) != EXES:
            raise ValueError('Expected only the TailShare executable pair')
        files = {name: archive.read(name) for name in sorted(EXES)}
    if not all(data.startswith(b'MZ') for data in files.values()):
        raise ValueError('Invalid Windows executable')
    legal.verify(dist / legal.NAME)
    files[legal.NAME] = (dist / legal.NAME).read_bytes()
    files['TailShare.portable'] = b'Data\r\n'
    files['README.txt'] = Path(__file__).with_name('portable.txt').read_bytes()
    release.mkdir(parents=True, exist_ok=True)
    target = release / 'TailShare-Portable-x64.zip'
    with ZipFile(target, 'x', ZIP_DEFLATED) as out:
        for name, data in files.items():
            out.writestr(name, data)
    return target


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('dist', type=Path)
    parser.add_argument('release', type=Path)
    args = parser.parse_args()
    print(package(args.dist, args.release))
