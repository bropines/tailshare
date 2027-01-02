from pathlib import Path
import shutil
import stat
import tempfile
import unittest
from zipfile import ZipFile

import check_version
import package_mcp
import package_full


class ReleaseTest(unittest.TestCase):
    def test_full_notices(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "LICENSE").write_text(" ")
            (root / "license.go").write_text("package license")
            with self.assertRaisesRegex(ValueError, "Missing module license"):
                package_full.notices(root)
            (root / "LICENSE").write_text("terms")
            (root / "sub").mkdir()
            (root / "sub/NOTICE.txt").write_text("notice")
            self.assertEqual(package_full.notices(root),
                             {"LICENSE": b"terms", "sub/NOTICE.txt": b"notice"})

    def test_full_inventory(self):
        settings = [{"Key": key, "Value": value} for key, value in
                    [("-tags", "ts_omit_logtail"), ("GOOS", "linux"), ("GOARCH", "amd64")]]
        info = dict(Settings=settings, Path=package_full.CLI, GoVersion="go1.27.5", Deps=[])
        def inventory():
            return package_full.inventory(info, package_full.CLI, "go1.27.5")
        with self.assertRaisesRegex(ValueError, "Missing embedded"):
            inventory()
        dep = dict(Path="tailscale.com", Version="v1.0.0", Sum="h1:abc")
        info["Deps"].append(dep)
        self.assertEqual(inventory()[1], {"tailscale.com@v1.0.0": "h1:abc"})
        dep["Replace"] = {"Path": "../other"}
        with self.assertRaisesRegex(ValueError, "Unverified"):
            inventory()
        settings[0]["Value"] += ",tailshare_quic"
        with self.assertRaisesRegex(ValueError, "Unexpected"):
            inventory()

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
