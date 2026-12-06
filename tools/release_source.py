"""Fingerprint a local working tree for release provenance."""
import hashlib
import json
import os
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
    rows = [line.split("\t")[1:] for line in build_info[1:]]
    settings = dict(row[1].split("=", 1) for row in rows if len(row) == 2 and row[0] == "build")
    required = {"vcs": "git", "vcs.revision": commit, "vcs.modified": "false",
                "GOOS": target_os, "GOARCH": target_arch, "CGO_ENABLED": "0", "-trimpath": "true"}
    if (["path", entry] not in rows or any(row and row[0] == "=>" for row in rows)
            or any(settings.get(key) != value for key, value in required.items())):
        raise ValueError("Go binary entrypoint, source or target differs from release: " + name)
