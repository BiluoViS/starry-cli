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

    def test_ambiguous_windows_directory_spellings_reject_before_extract(self):
        for names in ({"Docs/one.txt", "docs/two.txt"},
                      {"docs/Nested/one.txt", "docs/nested/two.txt"}):
            with self.subTest(names=names):
                digest = self.write_archive(installer.REQUIRED | names)
                output = self.root / digest[:12]
                with self.assertRaisesRegex(ValueError, "Windows payload path"):
                    installer.extract_payload(self.archive, digest, PREFIX, output)
                self.assertFalse(output.exists())

    def test_file_directory_prefix_conflict_reject_before_extract(self):
        for names in ({"docs", "docs/one.txt"}, {"Docs", "docs/one.txt"}):
            with self.subTest(names=names):
                digest = self.write_archive(installer.REQUIRED | names)
                output = self.root / digest[:12]
                with self.assertRaisesRegex(ValueError, "Windows payload path"):
                    installer.extract_payload(self.archive, digest, PREFIX, output)
                self.assertFalse(output.exists())

    def test_explicit_directory_spelling_conflict_reject_before_extract(self):
        directory = tarfile.TarInfo(f"{PREFIX}/Docs")
        directory.type = tarfile.DIRTYPE
        digest = self.write_archive(installer.REQUIRED | {"docs/one.txt"}, directory)
        with self.assertRaisesRegex(ValueError, "Windows payload path"):
            installer.extract_payload(self.archive, digest, PREFIX, self.payload)
        self.assertFalse(self.payload.exists())

    def test_author_rejects_ambiguous_namespace_before_xml_write(self):
        for index, names in enumerate(({"Docs/one.txt", "docs/two.txt"},
                                       {"docs/Nested/one.txt", "docs/nested/two.txt"},
                                       {"docs", "docs/one.txt"},
                                       {"Docs", "docs/one.txt"},
                                       {"docs/File.txt", "docs/file.txt"})):
            with self.subTest(names=names):
                output = self.root / f"bad-{index}.wxs"
                with self.assertRaisesRegex(ValueError, "Windows payload path"):
                    installer.author_payload(output, self.payload, installer.REQUIRED | names)
                self.assertFalse(output.exists())

    def test_exact_shared_directory_restores_and_has_unique_wix_ids(self):
        shared = {"docs/one.txt", "docs/two.txt", "docs/nested/one.txt"}
        explicit = tarfile.TarInfo(f"{PREFIX}/docs")
        explicit.type = tarfile.DIRTYPE
        files = installer.REQUIRED | shared
        digest = self.write_archive(files, explicit)
        extracted = installer.extract_payload(self.archive, digest, PREFIX, self.payload)
        self.assertEqual(extracted, files)
        for name in files:
            self.assertEqual((self.payload / name).read_bytes(), name.encode("ascii"))
        authored = self.root / "shared.wxs"
        installer.author_payload(authored, self.payload, extracted)
        ns = {"w": installer.NS}
        doc = ET.parse(authored)
        directories = doc.findall(".//w:Directory", ns)
        components = doc.findall(".//w:Component", ns)
        dir_ids = [row.get("Id") for row in directories]
        component_ids = [row.get("Id") for row in components]
        guids = [row.get("Guid") for row in components]
        self.assertEqual(len(dir_ids), len(set(dir_ids)))
        self.assertEqual(len(component_ids), len(set(component_ids)))
        self.assertEqual(len(guids), len(set(guids)))
        self.assertEqual(len(directories), 2)
        self.assertEqual(len(components), len(files) + 2)
        directory_by_name = {row.get("Name"): row.get("Id") for row in directories}
        file_components = {}
        for component in components:
            file = component.find("w:File", ns)
            if file is None:
                continue
            rel = Path(file.get("Source")).relative_to(self.payload).as_posix()
            expected_dir = ("StarryCliDirectory" if "/" not in rel else
                            directory_by_name[Path(rel).parent.name])
            self.assertEqual(component.get("Directory"), expected_dir)
            self.assertEqual(file.get("Name"), Path(rel).name)
            file_components[rel] = (component.get("Id"), component.get("Guid"))
        self.assertEqual(set(file_components), files)
        second = self.root / "same.wxs"
        installer.author_payload(second, self.payload, reversed(sorted(extracted)))
        self.assertEqual(authored.read_bytes(), second.read_bytes())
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
                self.assertFalse((self.root / digest[:12]).exists())

    def test_rejects_symlinks_and_incomplete_packages(self):
        link = tarfile.TarInfo(f"{PREFIX}/link")
        link.type = tarfile.SYMTYPE
        link.linkname = "starry-cli.exe"
        digest = self.write_archive(installer.REQUIRED, link)
        with self.assertRaisesRegex(ValueError, "invalid Windows payload path"):
            installer.extract_payload(self.archive, digest, PREFIX, self.payload)
        self.assertFalse(self.payload.exists())
        digest = self.write_archive(installer.REQUIRED - {"starry-cli.exe"})
        with self.assertRaisesRegex(ValueError, "missing Windows payload files"):
            installer.extract_payload(self.archive, digest, PREFIX, self.root / "incomplete")
        self.assertFalse((self.root / "incomplete").exists())


if __name__ == "__main__":
    unittest.main()
