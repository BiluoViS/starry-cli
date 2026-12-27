"""Fingerprint a local working tree for release provenance."""
import hashlib
import json
import os
import re
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parent.parent


def git(repo, *args):
    return subprocess.check_output(["git", "-C", str(repo), *args])


def revision(repo):
    return {
        "baseCommit": git(repo, "rev-parse", "HEAD").decode().strip(),
        "dirty": bool(git(repo, "status", "--porcelain")),
    }


def snapshot(repo):
    files = git(repo, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
    inventory = []
    for name in sorted(set(files.decode().split("\0")) - {""}):
        path = repo / name
        if path.is_file() and path.name != ".DS_Store" and not path.name.startswith("._"):
            inventory.append({"path": name, "sha256": hashlib.sha256(path.read_bytes()).hexdigest()})
    encoded = json.dumps(inventory, sort_keys=True, separators=(",", ":")).encode()
    return {**revision(repo), "sourceDigest": hashlib.sha256(encoded).hexdigest(), "files": inventory}


def locked_go_version(repo=ROOT):
    match = re.search(r"(?m)^go ([0-9]+\.[0-9]+\.[0-9]+)$",
                      (repo / "go.mod").read_text(encoding="utf-8"))
    if not match:
        raise ValueError("release requires an exact patched Go version in go.mod")
    return "go" + match.group(1)


def check_go_build_version(build_info, expected):
    header = build_info[0].rsplit(None, 1) if build_info else []
    if len(header) != 2 or header[-1] != expected:
        raise ValueError("Go binary toolchain does not match locked release")

def verify_go_binary(input_file, name, commit):
    program, target_os, target_arch = name.removeprefix("starry-").split("-")
    entry = f"github.com/allenvissong-source/starry-cli/cmd/starry-{program}"
    # Go reads build information without executing foreign-platform binaries.
    with tempfile.TemporaryDirectory(prefix="starry-binary-source-") as tmp:
        path = Path(tmp) / "program"
        path.write_bytes(input_file.read())
        build_info = subprocess.check_output(
            ["go", "version", "-m", str(path)], text=True,
            env={**os.environ, "GOWORK": "off", "GOTOOLCHAIN": "local"},
        ).splitlines()
    check_go_build_version(build_info, locked_go_version())
    rows = [line.split("\t")[1:] for line in build_info[1:]]
    settings = dict(row[1].split("=", 1) for row in rows if len(row) == 2 and row[0] == "build")
    required = {"vcs": "git", "vcs.revision": commit, "vcs.modified": "false",
                "GOOS": target_os, "GOARCH": target_arch, "CGO_ENABLED": "0", "-trimpath": "true"}
    if (["path", entry] not in rows or any(row and row[0] == "=>" for row in rows)
            or any(settings.get(key) != value for key, value in required.items())):
        raise ValueError("Go binary entrypoint, source or target differs from release: " + name)
