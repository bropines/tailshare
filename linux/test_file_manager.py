import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from file_manager import launchers, update


class InstallerTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.script = self.root / "Folder with spaces" / "tailshare.py"
        self.script.parent.mkdir()
        self.script.write_text("import sys, json; print(json.dumps(sys.argv[1:]))")
        helper = self.script.with_name("tailshare")
        helper.touch(mode=0o755)
        self.receipt = self.root / "tailshare/launchers-v1.json"
        self.desktop, self.action = [path for path, _, _ in launchers(self.root, self.script)]

    def test_roundtrip(self):
        import json
        for _ in range(2):
            update(self.root, self.script, True)
        self.assertIn(f'Exec=/usr/bin/python3 "{self.script}" -- %F', self.desktop.read_text())
        self.assertNotIn("Autostart", self.desktop.read_text())
        self.assertTrue(os.access(self.action, os.X_OK))
        names = ["-filename", "Подборка 1", "a;$(echo hello)", 'x".txt']
        def run(uri):
            return subprocess.check_output([self.action, *names], cwd=self.root, text=True,
                                           env={"NAUTILUS_SCRIPT_CURRENT_URI": uri})
        self.assertEqual(json.loads(run(self.root.as_uri())), ["--", *(str(self.root / n) for n in names)])
        self.assertEqual(run("smb://server/dir"), "")
        for _ in range(2):
            update(self.root, self.script, False)
        self.assertFalse(self.desktop.exists() or self.action.exists())

    def test_icons_and_legacy_uninstall(self):
        update(self.root, self.script, True)
        icons = list((self.root / "icons/hicolor").glob("*/apps/*.svg"))
        self.assertEqual({i.name for i in icons}, {"io.github.bropines.TailShare.svg",
                                                   "io.github.bropines.TailShare-symbolic.svg"})
        self.assertIn("Icon=io.github.bropines.TailShare", self.desktop.read_text())
        icons[0].write_text("foreign")
        with self.assertRaises(ValueError):
            update(self.root, self.script, False)
        self.assertTrue(self.desktop.exists() and self.action.exists())
        self.assertEqual(icons[0].read_text(), "foreign")
        self.receipt.unlink()  # Pre-receipt installation.
        for icon in icons:
            icon.unlink()
        self.desktop.write_text(self.desktop.read_text().replace("Icon=io.github.bropines.TailShare", "Icon=mail-send"))
        update(self.root, self.script, False)
        self.assertFalse(self.desktop.exists() or self.action.exists())

    def test_upgrade_legacy_desktop(self):
        for path, data, mode in launchers(self.root, self.script):
            path.parent.mkdir(parents=True)
            path.write_bytes(data.replace(b"Icon=io.github.bropines.TailShare", b"Icon=mail-send"))
            path.chmod(mode)
        update(self.root, self.script, True)
        self.assertIn("Icon=io.github.bropines.TailShare", self.desktop.read_text())
        self.assertTrue(self.receipt.is_file())
        update(self.root, self.script, False)
        self.assertFalse(self.receipt.exists())

    def test_upgrade_icons_and_rollback(self):
        update(self.root, self.script, True)
        self.receipt.unlink()  # Icons from the release before receipts.
        icons = list((self.root / "icons/hicolor").glob("*/apps/*.svg"))
        with patch("file_manager.__file__", str(self.script)):
            for _ in range(2):
                for icon in icons:
                    self.script.with_name(icon.name).write_bytes(icon.read_bytes() + b"\n")
                update(self.root, self.script, True)
                for icon in icons:
                    self.assertEqual(icon.read_bytes(), self.script.with_name(icon.name).read_bytes())
            before = {p: p.read_bytes() for p in [*icons, self.receipt]}
            for icon in icons:
                self.script.with_name(icon.name).write_bytes(icon.read_bytes() + b"\n")
            replace = os.replace

            def fail_receipt(src, dst):
                if dst == self.receipt:
                    raise OSError("disk full")
                replace(src, dst)

            with patch("file_manager.os.replace", fail_receipt), self.assertRaises(OSError):
                update(self.root, self.script, True)
            self.assertEqual(before, {p: p.read_bytes() for p in before})
            icons[1].write_bytes(b"edited")
            with self.assertRaises(ValueError):
                update(self.root, self.script, True)
            self.assertEqual(icons[1].read_bytes(), b"edited")
            self.assertEqual(icons[0].read_bytes(), before[icons[0]])

    def test_receipt_conflicts(self):
        self.receipt.parent.mkdir()
        self.receipt.symlink_to(self.script)
        with self.assertRaises(ValueError):
            update(self.root, self.script, True)
        self.assertFalse(self.desktop.exists())
        self.receipt.unlink()
        self.receipt.write_text("foreign")
        with self.assertRaises(ValueError):
            update(self.root, self.script, True)
        self.assertEqual(self.receipt.read_text(), "foreign")

    def test_conflicts(self):
        self.action.parent.mkdir(parents=True)
        self.action.write_text("foreign")
        for install in (True, False):
            with self.assertRaises(ValueError):
                update(self.root, self.script, install)
            self.assertFalse(self.desktop.exists())
            self.assertEqual(self.action.read_text(), "foreign")
        self.action.unlink()
        self.action.symlink_to(self.script)
        with self.assertRaises(ValueError):
            update(self.root, self.script, True)
        self.assertTrue(self.action.is_symlink())
