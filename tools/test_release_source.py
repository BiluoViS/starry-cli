from pathlib import Path
import tempfile
import unittest
from release_source import check_go_build_version, locked_go_version


class ReleaseToolchainTest(unittest.TestCase):
    def test_requires_exact_patched_version(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "go.mod").write_text("module example.invalid/example\n\ngo 1.26\n")
            with self.assertRaisesRegex(ValueError, "exact patched"):
                locked_go_version(root)
            (root / "go.mod").write_text("module example.invalid/example\n\ngo 1.26.12\n")
            self.assertEqual(locked_go_version(root), "go1.26.12")

    def test_reads_actual_toolchain_from_binary_build_info(self):
        check_go_build_version(["/tmp/program: go1.26.12"], "go1.26.12")
        for build_info in ([], [""], ["/tmp/program: go1.26.4"], ["/tmp/program: devel"]):
            with self.subTest(build_info=build_info):
                with self.assertRaisesRegex(ValueError, "toolchain"):
                    check_go_build_version(build_info, "go1.26.12")


if __name__ == "__main__":
    unittest.main()
