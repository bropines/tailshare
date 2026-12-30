"""Language resolution, catalog integrity and helper compatibility."""
import ast
import os
from pathlib import Path
import stat
from string import Formatter
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import tailshare_i18n as i18n


class LanguageTest(unittest.TestCase):
    def test_system(self):
        for env, expected in (
            ({}, "en"),
            ({"LANG": "ru_RU.UTF-8"}, "ru"),
            ({"LANG": "fr_FR.UTF-8"}, "en"),
            ({"LANG": "ru_RU", "LC_MESSAGES": "C.UTF-8"}, "en"),
            ({"LC_MESSAGES": "ru", "LC_ALL": "en_US.UTF-8"}, "en"),
            ({"LANGUAGE": "ru-BY:en", "LANG": "C.UTF-8"}, "ru"),
            ({"LANGUAGE": "de:ru", "LANG": "ru_RU"}, "en"),
        ):
            self.assertEqual(i18n.system_language(env), expected)

    def test_saved_preference_and_installer(self):
        with tempfile.TemporaryDirectory() as root, patch.dict(os.environ, XDG_CONFIG_HOME=root, LANGUAGE="en"):
            def help_text():
                return subprocess.check_output(
                    [sys.executable, "-B", str(Path(__file__).with_name("file_manager.py")), "--help"],
                    text=True)
            self.assertEqual(i18n.load_choice(), "system")
            self.assertIn("Usage", help_text())
            i18n.save_choice("ru")
            self.assertEqual(i18n.load_choice(), "ru")
            self.assertEqual(stat.S_IMODE(i18n.language_path().stat().st_mode), 0o600)
            self.assertIn("Использование", help_text())
            i18n.save_choice("en")
            self.assertIn("Usage", help_text())
            with self.assertRaises(ValueError):
                i18n.save_choice("fr")
            i18n.language_path().write_bytes(b"bad\xff")
            self.assertEqual(i18n.load_choice(), "system")
            i18n.save_choice("system")
            self.assertEqual(i18n.load_choice(), "system")

    def test_drive_opt_in(self):
        with tempfile.TemporaryDirectory() as root, patch.dict(os.environ, XDG_CONFIG_HOME=root):
            self.assertFalse(i18n.load_drive())
            i18n.save_drive(True)
            self.assertTrue(i18n.load_drive())
            i18n.save_drive(False)
            self.assertFalse(i18n.load_drive())

    def test_catalog(self):
        def fields(s):
            return sorted(key for _, key, _, _ in Formatter().parse(s) if key)
        keys = set()
        for name in ("tailshare.py", "tailshare_i18n.py", "file_manager.py", "integration.py"):
            for node in ast.walk(ast.parse(Path(__file__).with_name(name).read_text())):
                if isinstance(node, ast.Call) and getattr(node.func, "id", None) == "tr":
                    key = ast.literal_eval(node.args[0])
                    self.assertIn(key, i18n.RU)
                    self.assertEqual(fields(key), fields(i18n.RU[key]))
                    self.assertEqual(fields(key), sorted(kw.arg for kw in node.keywords))
                    keys.add(key)
        self.assertEqual(keys, i18n.RU.keys())

    def test_bridge_and_units(self):
        with patch.object(i18n, "LANGUAGE", "en"):
            self.assertEqual(i18n.service_message({"message": "Доставлено"}), "Delivered")
            self.assertEqual(i18n.service_message({"message": "Тест", "messageEn": "Test"}), "Test")
            self.assertEqual(i18n.size_text(2500), "2.5 kB")
        with patch.object(i18n, "LANGUAGE", "ru"):
            self.assertEqual(i18n.service_message({"message": "Доставлено", "messageEn": "Delivered"}), "Доставлено")
            self.assertEqual(i18n.service_message({"message": "invalid link"}), "Некорректная ссылка")
            self.assertEqual(i18n.size_text(2500), "2,5 кБ")
            raw = "Failed to connect to local Tailscale daemon for /localapi/v0/status"
            self.assertIn("Нет связи с Tailscale", i18n.service_message({"message": raw}))
