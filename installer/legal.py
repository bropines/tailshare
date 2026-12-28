"""Bundle project terms, the source offer and the reviewed dependency notices."""
from hashlib import sha256
from pathlib import Path
from zipfile import ZipFile, ZIP_DEFLATED
import sys
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
NAME = "TailShare-Legal.zip"
NOTICES = "THIRD-PARTY-NOTICES.zip"
# Same normal dependency graph as 0.3.2. Refresh after reviewing any changes.
DIGEST = "d6b9e1e2cd0f451f24a6fa81891b1945470b4642752d0480d8e1f93af7057a00"
DOCS = ("LICENSE", "NOTICE", "LICENSES/BSD-3-Clause.txt", "LICENSES/AGPL-3.0-only.txt",
        "LICENSES/MIT.txt", "third_party/Glossa.txt", "LICENSING.md", "LICENSING.ru.md",
        "THIRD_PARTY.md", "PRIVACY.md", "SECURITY.md", "CHANGELOG.md", "SOURCE.txt",
        "docs/dependencies/go-modules.txt", "docs/dependencies/rust-windows.txt")


def bundle(target):
    cache = ROOT / "dist" / NOTICES
    if cache.exists():
        data = cache.read_bytes()
    else:
        url = f"https://github.com/bropines/tailshare/releases/download/v0.3.2/{NOTICES}"
        with urllib.request.urlopen(url, timeout=90) as response:
            data = response.read(2 << 20)
    if sha256(data).hexdigest() != DIGEST:
        raise ValueError("Unexpected dependency notices archive")
    with ZipFile(target, "w", ZIP_DEFLATED) as out:
        for name in DOCS:
            out.write(ROOT / name, name)
        out.writestr(NOTICES, data)


def verify(path):
    with ZipFile(path) as archive:
        if sorted(archive.namelist()) != sorted((*DOCS, NOTICES)):
            raise ValueError("Invalid legal bundle")
        if sha256(archive.read(NOTICES)).hexdigest() != DIGEST:
            raise ValueError("Wrong dependency notices")
        for name in DOCS:
            if archive.read(name) != (ROOT / name).read_bytes():
                raise ValueError(f"Stale legal document: {name}")


if __name__ == "__main__":
    bundle(Path(sys.argv[1]) / NAME)
