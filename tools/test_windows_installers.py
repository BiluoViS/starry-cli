"""Tests for the Windows release payload, without WiX or an installed CLI."""
import hashlib
import importlib.util
import io
from pathlib import Path
import tarfile
import tempfile
import unittest
import xml.etree.ElementTree as ET


spec = importlib.util.spec_from_file_location(
    "windows_installer", Path(__file__).with_name("package-windows-installers.py"))
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)
PREFIX = "starry-cli-windows-amd64"


class WindowsInstallerTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.archive = self.root / "payload.tar.gz"
        self.payload = self.root / "payload"

    def write_archive(self, files, extra=None):
        with tarfile.open(self.archive, "w:gz") as tar:
            for name in sorted(files):
                member = tarfile.TarInfo(f"{PREFIX}/{name}")
                data = name.encode("ascii")
                member.size = len(data)
                tar.addfile(member, io.BytesIO(data))
            if extra is not None:
                tar.addfile(extra)
        return hashlib.sha256(self.archive.read_bytes()).hexdigest()

    def test_payload_and_stable_components(self):
        files = installer.REQUIRED | {"starry-format-host.exe", "FORMAT_HOST_NOTICES",
                                      "starry-community/references/commands.md"}
        digest = self.write_archive(files)
        extracted = installer.extract_payload(self.archive, digest, PREFIX, self.payload)
        self.assertEqual(extracted, files)
        for name in files:
            self.assertEqual((self.payload / name).read_bytes(), name.encode("ascii"))
        authored = self.root / "payload.wxs"
        installer.author_payload(authored, self.payload, extracted)
        ns = {"w": installer.NS}
        components = ET.parse(authored).findall(".//w:Component", ns)
        ids = {c.find("w:File", ns).get("Name"): c.get("Guid")
               for c in components if c.find("w:File", ns) is not None}
        self.assertEqual(set(ids), {Path(name).name for name in files})
        installer.author_payload(authored, self.payload, installer.REQUIRED)
        for c in ET.parse(authored).findall(".//w:Component", ns):
            self.assertEqual(c.get("Guid"), ids[c.find("w:File", ns).get("Name")])

    def test_rejects_bad_checksum_before_extraction(self):
        self.write_archive(installer.REQUIRED)
        with self.assertRaisesRegex(ValueError, "checksum mismatch"):
            installer.extract_payload(self.archive, "0" * 64, PREFIX, self.payload)
        self.assertFalse(self.payload.exists())

    def test_rejects_invalid_windows_paths(self):
        for name in ("../outside", "NUL.txt", "FILE-CAPABILITIES.JSON", "stream:secret", "name."):
            with self.subTest(name=name):
                digest = self.write_archive(installer.REQUIRED | {name})
                with self.assertRaisesRegex(ValueError, "Windows payload path"):
                    installer.extract_payload(self.archive, digest, PREFIX, self.root / (digest[:12]))

    def test_rejects_symlinks_and_incomplete_packages(self):
        link = tarfile.TarInfo(f"{PREFIX}/link")
        link.type = tarfile.SYMTYPE
        link.linkname = "starry-cli.exe"
        digest = self.write_archive(installer.REQUIRED, link)
        with self.assertRaisesRegex(ValueError, "invalid Windows payload path"):
            installer.extract_payload(self.archive, digest, PREFIX, self.payload)
        digest = self.write_archive(installer.REQUIRED - {"starry-cli.exe"})
        with self.assertRaisesRegex(ValueError, "missing Windows payload files"):
            installer.extract_payload(self.archive, digest, PREFIX, self.root / "incomplete")


if __name__ == "__main__":
    unittest.main()
