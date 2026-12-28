from hashlib import sha256
from pathlib import Path
import tempfile
import unittest
from zipfile import ZipFile

from portable import package
import legal


class PortableTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dist = Path(tmp.name)
        self.release = self.dist / 'release'
        self.archive = self.dist / 'TailShare-windows-amd64.zip'
        self.pair = {'tailshare.exe': b'MZhost', 'tailshare-ui.exe': b'MZui'}

    def write(self, files):
        with ZipFile(self.archive, 'w') as archive:
            for name, payload in files.items():
                archive.writestr(name, payload)
        digest = sha256(self.archive.read_bytes()).hexdigest()
        (self.dist / 'SHA256SUMS.windows').write_text(f'{digest}  {self.archive.name}\n')

    def test_pair_is_preserved(self):
        self.write(self.pair)
        with self.assertRaises(FileNotFoundError):
            package(self.dist, self.release)
        legal.bundle(self.dist / legal.NAME)
        with ZipFile(package(self.dist, self.release)) as out:
            self.assertEqual(set(out.namelist()), set(self.pair) | {'README.txt','TailShare.portable', legal.NAME})
            for name, data in self.pair.items():
                self.assertEqual(out.read(name), data)
        with self.assertRaises(FileExistsError):
            package(self.dist, self.release)

    def test_rejects_mixed_inputs(self):
        for files in ({'tailshare.exe': b'MZhost'}, {**self.pair, 'identity.pem': b'fake'},
                      {**self.pair, 'tailshare-ui.exe': b'broken'}):
            self.write(files)
            with self.assertRaises(ValueError):
                package(self.dist, self.release)
        self.write(self.pair)
        self.archive.write_bytes(b'changed')
        with self.assertRaises(ValueError):
            package(self.dist, self.release)
        self.assertFalse(self.release.exists())
