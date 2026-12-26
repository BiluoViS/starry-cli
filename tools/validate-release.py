"""Verify archives, provenance, capabilities and all standalone Skill references."""
import argparse
import hashlib
import json
from pathlib import Path, PurePosixPath
import posixpath
import re
import sys
import tarfile
import zipfile

sys.dont_write_bytecode = True
from release_source import ROOT, snapshot, verify_go_binary
from mcp_notices import render as mcp_notices
from format_host_release import TARGETS, read_inputs, verify_archive

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("release_directory", type=Path)
parser.add_argument("--format-host-dir", required=True, type=Path,
                    help="directory containing the original format host build inputs")
args = parser.parse_args()
root = args.release_directory.resolve()
if not args.format_host_dir.is_dir():
    parser.error("--format-host-dir must name an existing build input directory")
source = ROOT
skills = ("starry-community", "starry-character", "starry-worldbook", "starry-assets")
manifest = json.loads((root / "release-manifest.json").read_text())
if manifest.get("version") != (source / "VERSION").read_text().strip() or manifest.get("releaseId") != "v" + manifest["version"]:
    raise ValueError("release version does not match authoritative VERSION")
if manifest.get("source", {}).get("dirty") is not False:
    raise ValueError("official release source is dirty")
if set(manifest) != {"version", "releaseId", "builtAt", "source", "defaultEndpoints", "skills"}:
    raise ValueError("unexpected fields in public release manifest")
source_fields = {"baseCommit", "dirty", "sourceDigest"}
if set(manifest["source"]) != source_fields:
    raise ValueError("unexpected fields in public source provenance")
if manifest.get("defaultEndpoints") != {"backendUrl": "https://api.dustarry.com/api/",
                                      "publicWebUrl": "https://dustarry.com/",
                                      "filesBase": "https://files.dustarry.com/", "mediaBase": "https://media.dustarry.com/", "environment": "production", "deploymentId": "production:official", "dataRealmId": "shared", "entranceId": "global", "filesProtocol": "starry-files-v1"}:
    raise ValueError("release does not declare production endpoints")
checkout = snapshot(source)
if manifest["source"] != {key: checkout[key] for key in source_fields}:
    raise ValueError("source revision or content changed after packaging")
checksums = {}
for line in (root / "SHA256SUMS").read_text().splitlines():
    digest, name = line.split()
    if not re.fullmatch(r"[0-9a-f]{64}", digest) or Path(name).name != name or name in checksums:
        raise ValueError("invalid checksum entry")
    checksums[name] = digest
expected = {f"{program}-{target}.tar.gz" for program in ("starry-cli", "starry-mcp") for target in TARGETS}
expected_mcp_notices = mcp_notices().encode()
if set(checksums) != expected | {"starry-skills-v1.zip"}:
    raise ValueError("missing or extra release artifact")
def validate_skills(files, prefix=""):
    for skill in skills:
        base = prefix + skill + "/"
        text = files[base + "SKILL.md"].decode()
        header = re.match(r"^---\nname: ([a-z0-9-]+)\ndescription: ([^\n]+)\n---\n", text)
        if not header or header[1] != skill or ": " in header[2] or len(text.splitlines()) >= 500:
            raise ValueError("invalid Skill frontmatter or length")
        for name, data in files.items():
            if not name.startswith(base):
                continue
            original = source / "skills" / name.removeprefix(prefix)
            if not original.is_file() or original.read_bytes() != data:
                raise ValueError("packaged Skill differs from source: " + name)
            if name.endswith(".md"):
                for target in re.findall(r"\[[^\]]+\]\(([^)]+)\)", data.decode()):
                    if "://" not in target:
                        resolved = posixpath.normpath(posixpath.join(posixpath.dirname(name), target.split("#")[0]))
                        if not resolved.startswith(base) or resolved not in files:
                            raise ValueError("Skill reference is not standalone: " + name + " -> " + target)
        actual = {name.removeprefix(base) for name in files if name.startswith(base)}
        wanted = {p.relative_to(source / "skills" / skill).as_posix() for p in (source / "skills" / skill).rglob("*")
                  if p.is_file() and p.name != ".DS_Store" and not p.name.startswith("._")}
        if actual != wanted:
            raise ValueError("incomplete Skill inventory")
for name, digest in checksums.items():
    package = root / name
    if hashlib.sha256(package.read_bytes()).hexdigest() != digest:
        raise ValueError("checksum mismatch")
    if name.endswith(".zip"):
        with zipfile.ZipFile(package) as archive:
            names = archive.namelist()
            if len(names) != len(set(names)):
                raise ValueError("duplicate ZIP path")
            for item in names:
                path = PurePosixPath(item)
                if item == "LICENSE":
                    if archive.read(item) != (source / "LICENSE").read_bytes():
                        raise ValueError("Skills license differs from source")
                    continue
                if path.is_absolute() or ".." in path.parts or path.parts[0] not in skills:
                    raise ValueError("unsafe ZIP path")
            if "LICENSE" not in names:
                raise ValueError("missing Skills license")
            validate_skills({item: archive.read(item) for item in names})
        continue
    prefix = name.removesuffix(".tar.gz")
    with tarfile.open(package) as archive:
        members = archive.getmembers()
        names = {member.name.rstrip("/") for member in members}
        if len(names) != len(members):
            raise ValueError("duplicate archive path")
        for member in members:
            path = PurePosixPath(member.name)
            if path.is_absolute() or ".." in path.parts or path.parts[0] != prefix or not (member.isfile() or member.isdir()):
                raise ValueError("unsafe archive member")
            if path.name == ".DS_Store" or path.name.startswith("._"):
                raise ValueError("system metadata in release")
        if name.startswith("starry-mcp-"):
            binary = "starry-mcp.exe" if "-windows-" in name else "starry-mcp"
            allowed = {prefix, *(prefix + "/" + item for item in
                       (binary, "README.md", ".env.example", "LICENSE",
                        "THIRD_PARTY_NOTICES", "release-manifest.json"))}
            if names != allowed or not archive.getmember(prefix + "/" + binary).mode & 0o111:
                raise ValueError("invalid MCP package inventory or executable")
            verify_go_binary(archive.extractfile(prefix + "/" + binary), prefix, manifest["source"]["baseCommit"])
            for packaged, original in (("README.md", "MCP.md"), (".env.example", ".env.example"),
                                       ("LICENSE", "LICENSE")):
                if archive.extractfile(prefix + "/" + packaged).read() != (source / original).read_bytes():
                    raise ValueError("MCP instructions or license differ from source")
            if archive.extractfile(prefix + "/THIRD_PARTY_NOTICES").read() != expected_mcp_notices:
                raise ValueError("MCP module license inventory differs from build graph")
            if json.loads(archive.extractfile(prefix + "/release-manifest.json").read()) != manifest:
                raise ValueError("MCP release provenance differs")
            print(json.dumps({"package": name, "sha256": digest}))
            continue
        binary = "starry-cli.exe" if "-windows-" in name else "starry-cli"
        if prefix + "/" + binary not in names:
            raise ValueError("missing CLI")
        if not archive.getmember(prefix + "/" + binary).mode & 0o111:
            raise ValueError("CLI is not executable")
        verify_go_binary(archive.extractfile(prefix + "/" + binary), prefix, manifest["source"]["baseCommit"])
        if archive.extractfile(prefix + "/README.md").read() != (source / "INSTALL.md").read_bytes():
            raise ValueError("packaged install instructions differ from source")
        if archive.extractfile(prefix + "/FILES.md").read() != (source / "FILES.md").read_bytes():
            raise ValueError("packaged file instructions differ from source")
        if archive.extractfile(prefix + "/LICENSE").read() != (source / "LICENSE").read_bytes():
            raise ValueError("CLI license differs from source")
        if archive.extractfile(prefix + "/THIRD_PARTY_NOTICES").read() != (source / "THIRD_PARTY_NOTICES").read_bytes():
            raise ValueError("CLI third-party notices differ from source")
        target = prefix.removeprefix("starry-cli-")
        host_files, has_host = verify_archive(archive, prefix, target, read_inputs(args.format_host_dir, target))
        allowed = {prefix, *(prefix + "/" + item for item in
                   (binary, "README.md", "FILES.md", "LICENSE", "THIRD_PARTY_NOTICES",
                    "release-manifest.json")), *(prefix + "/" + item for item in host_files)}
        for member_name in names:
            if member_name not in allowed and not any(member_name == prefix + "/" + s or
                    member_name.startswith(prefix + "/" + s + "/") for s in skills):
                raise ValueError("unexpected release component: " + member_name)
        if json.loads(archive.extractfile(prefix + "/release-manifest.json").read()) != manifest:
            raise ValueError("embedded release provenance differs")
        files = {m.name: archive.extractfile(m).read() for m in members if m.isfile() and any(m.name.startswith(prefix + "/" + s + "/") for s in skills)}
        validate_skills(files, prefix + "/")
        print(json.dumps({"package": name, "skills": list(skills), "fileImportExport": has_host, "sha256": digest}))
print("Six CLI packages, six MCP packages and standalone Skills ZIP verified against exact source.")
