import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

import host


class HostTest(unittest.TestCase):
    def test_registration(self):
        extension = Path(__file__).parent / "extension/manifest.json"
        gecko = json.loads(extension.read_text(encoding="utf-8"))["browser_specific_settings"]["gecko"]
        with tempfile.TemporaryDirectory() as root, patch.object(host, "registry"), patch.object(
            host, "location", return_value=Path(root) / "host.json"
        ):
            for browser in host.BROWSERS:
                args = ["host.py", browser, "--install", sys.executable, "--id", "a" * 32]
                with patch.object(sys, "argv", args):
                    host.main()
                path = host.location(browser)
                manifest = json.loads(path.read_text(encoding="utf-8"))
                self.assertEqual(manifest["path"], str(Path(sys.executable).resolve()))
                if browser == "firefox":
                    self.assertEqual(manifest["allowed_extensions"], [gecko["id"]])
                else:
                    self.assertEqual(manifest["allowed_origins"], ["chrome-extension://" + "a" * 32 + "/"])
                with patch.object(sys, "argv", ["host.py", browser, "--remove"]):
                    host.main()
                self.assertFalse(path.exists())


if __name__ == "__main__":
    unittest.main()
