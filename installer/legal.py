"""Bundle project terms, the source offer and the reviewed dependency notices."""
from hashlib import sha256
from pathlib import Path
from zipfile import ZipFile, ZIP_DEFLATED
import sys

ROOT = Path(__file__).resolve().parents[1]
NAME = "TailShare-Legal.zip"
NOTICES = "THIRD-PARTY-NOTICES.zip"
DIGEST = "75c0be7e49de8b693b9abc9de42061861bf1e6c4245eb8d41a84d0d34f63ea38"
DOCS = ("LICENSE", "NOTICE", "LICENSES/BSD-3-Clause.txt", "LICENSES/AGPL-3.0-only.txt",
        "LICENSES/MIT.txt", "third_party/Glossa.txt", "LICENSING.md", "LICENSING.ru.md",
        "THIRD_PARTY.md", "PRIVACY.md", "SECURITY.md", "CHANGELOG.md", "SOURCE.txt",
        "docs/dependencies/go-modules.txt", "docs/dependencies/rust-windows.txt")


def bundle(target):
    data = (ROOT / "third_party" / NOTICES).read_bytes()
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
