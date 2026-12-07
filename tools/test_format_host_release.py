import io
from pathlib import Path
import struct
import tarfile
import tempfile
import unittest

from format_host_release import CAPABILITIES, NOTICES, TARGETS, read_inputs, stage, verify_archive


class FormatHostReleaseTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.inputs = root / "inputs"
        self.staging = root / "staging"
        self.target = "darwin-arm64"
        self.package_name = f"starry-cli-{self.target}"
        self.host = self.inputs / self.target / "starry-format-host"
        self.notices = self.host.with_suffix(".NOTICES")
        self.host.parent.mkdir(parents=True)
        self.staging.mkdir()

    def supply_host(self, cpu=0x0100000C, notices=b"fixture license"):
        self.host.write_bytes(struct.pack("<8I", 0xFEEDFACF, cpu, 0, 2, 0, 0, 0, 0))
        self.notices.write_bytes(notices)

    def archive(self, target):
        buffer = io.BytesIO()
        prefix = f"starry-cli-{target}"
        with tarfile.open(fileobj=buffer, mode="w") as archive:
            archive.add(self.staging / prefix, arcname=prefix)
        buffer.seek(0)
        return tarfile.open(fileobj=buffer)

    def test_missing_required_host_leaves_no_packages(self):
        with self.assertRaisesRegex(ValueError, "darwin-arm64: format host executable is missing"):
            stage(self.inputs, self.staging)
        self.assertEqual(list(self.staging.iterdir()), [])

    def test_wrong_architecture_and_empty_notices_fail(self):
        self.supply_host(cpu=0x01000007)
        with self.assertRaisesRegex(ValueError, "does not match the target"):
            stage(self.inputs, self.staging)
        self.supply_host(notices=b"  \n")
        with self.assertRaisesRegex(ValueError, "empty format host license notices"):
            stage(self.inputs, self.staging)

    def test_required_capabilities_and_optional_target_inventory(self):
        self.supply_host()
        stage(self.inputs, self.staging)
        for target in TARGETS:
            with self.subTest(target=target), self.archive(target) as archive:
                allowed, has_host = verify_archive(
                    archive, f"starry-cli-{target}", target, read_inputs(self.inputs, target))
                self.assertEqual(has_host, target == self.target)
                self.assertEqual(allowed, {CAPABILITIES, self.host.name, NOTICES}
                                 if has_host else {CAPABILITIES})

    def test_archive_rejects_changes_after_staging(self):
        self.supply_host()
        stage(self.inputs, self.staging)
        expected = read_inputs(self.inputs, self.target)
        package = self.staging / self.package_name
        for name, replacement, message in (
            (self.host.name, expected[0] + b"changed", "differ from build inputs"),
            (NOTICES, expected[1] + b"changed", "differ from build inputs"),
            (CAPABILITIES, b'{"fileImportExport":1}', "declaration differs"),
        ):
            with self.subTest(name=name):
                file = package / name
                original = file.read_bytes()
                file.write_bytes(replacement)
                with self.archive(self.target) as archive, self.assertRaisesRegex(ValueError, message):
                    verify_archive(archive, self.package_name, self.target, expected)
                file.write_bytes(original)
        (package / self.host.name).chmod(0o644)
        with self.archive(self.target) as archive, self.assertRaisesRegex(ValueError, "permissions"):
            verify_archive(archive, self.package_name, self.target, expected)


if __name__ == "__main__":
    unittest.main()
