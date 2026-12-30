from pathlib import Path
import shutil
import stat
import tempfile
import unittest
from zipfile import ZipFile

import check_version
import package_mcp


class ReleaseTest(unittest.TestCase):
    def test_metadata(self):
        tag = check_version.check_tag()
        self.assertTrue(tag.startswith("v"))
        with self.assertRaisesRegex(ValueError, "requested tag"):
            check_version.check_tag(tag + ".1")

    def test_mcp_archive(self):
        if shutil.which("go") is None:
            self.skipTest("Go not installed")
        with tempfile.TemporaryDirectory() as folder:
            out = package_mcp.package("linux-amd64", Path(folder))
            with ZipFile(out) as z:
                self.assertEqual(set(z.namelist()), {"tailshare-mcp", "README.md",
                                                     "LICENSE", "NOTICE", "Go-LICENSE", "Go-PATENTS"})
                self.assertTrue((z.getinfo("tailshare-mcp").external_attr >> 16) & stat.S_IXUSR)
                self.assertTrue(z.read("tailshare-mcp").startswith(b"\x7fELF"))
                self.assertIn(b"Microsoft", z.read("NOTICE"))
                self.assertIn(b"Bropines", z.read("LICENSE"))
            with self.assertRaises(ValueError):
                package_mcp.package("../../outside", Path(folder))


if __name__ == "__main__":
    unittest.main()
