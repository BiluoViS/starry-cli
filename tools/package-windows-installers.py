"""Build per-user Windows MSIs from the verified portable release archives."""
import argparse
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import tarfile
import tempfile
import uuid
import xml.etree.ElementTree as ET


NS = "http://wixtoolset.org/schemas/v4/wxs"
COMPONENT_NAMESPACE = uuid.UUID("4d9dad0d-1875-4796-9b30-b347e963452e")
ARCHES = {"amd64": "x64", "arm64": "arm64"}
REQUIRED = {"starry-cli.exe", "file-capabilities.json", "release-manifest.json",
            "LICENSE", "THIRD_PARTY_NOTICES", "README.md", "FILES.md"}
RESERVED = re.compile(r"CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9]", re.IGNORECASE)


def valid_windows_parts(parts):
    return all(re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.-]*", part)
               and not part.endswith(".") and not RESERVED.fullmatch(part.split(".", 1)[0])
               for part in parts)


def register_windows_member(tree, seen, path, is_directory):
    # A single case-insensitive tree owns both explicit and implicit
    # directories, while preserving the one exact spelling used by WiX.
    folded = path.as_posix().lower()
    if folded in seen:
        raise ValueError(f"duplicate Windows payload path: {path}")
    seen.add(folded)
    for index in range(1, len(path.parts) + 1):
        spelling = path.parts[:index]
        key = tuple(part.lower() for part in spelling)
        node = (spelling, is_directory or index < len(path.parts))
        if key in tree and tree[key] != node:
            raise ValueError(f"ambiguous Windows payload path (spelling or file/directory): {path}")
        tree[key] = node


def extract_payload(archive_path, digest, prefix, output):
    files, seen, tree = set(), set(), {}
    with archive_path.open("rb") as stream:
        if hashlib.file_digest(stream, "sha256").hexdigest() != digest:
            raise ValueError(f"checksum mismatch: {archive_path.name}")
        stream.seek(0)
        with tarfile.open(fileobj=stream, mode="r:gz") as archive:
            members = []
            for member in archive:
                path = PurePosixPath(member.name)
                if (not path.parts or path.parts[0] != prefix or
                        not valid_windows_parts(path.parts) or
                        not (member.isfile() or member.isdir())):
                    raise ValueError(f"invalid Windows payload path: {member.name}")
                relative = PurePosixPath(*path.parts[1:])
                register_windows_member(tree, seen, relative, member.isdir())
                if member.isfile():
                    if relative == PurePosixPath("."):
                        raise ValueError("payload root must be a directory")
                    members.append((member, relative))
                    files.add(relative.as_posix())
            if not REQUIRED <= files:
                raise ValueError(f"missing Windows payload files: {sorted(REQUIRED - files)}")
            # Validate the entire namespace and required inventory before
            # creating any destination directory or extracting member bytes.
            for member, relative in members:
                dest = output.joinpath(*relative.parts)
                dest.parent.mkdir(parents=True, exist_ok=True)
                with archive.extractfile(member) as source, dest.open("xb") as target:
                    shutil.copyfileobj(source, target)
    return files

def author_payload(output, payload, files):
    seen, tree, paths = set(), {}, []
    for name in sorted(files):
        path = PurePosixPath(name)
        if not path.parts or not valid_windows_parts(path.parts):
            raise ValueError(f"invalid Windows payload path: {name}")
        register_windows_member(tree, seen, path, False)
        paths.append(path)
    wix = ET.Element("Wix", xmlns=NS)
    fragment = ET.SubElement(wix, "Fragment")
    group = ET.SubElement(fragment, "ComponentGroup", Id="PortablePayload")
    directories = {PurePosixPath("."): "StarryCliDirectory"}

    def directory(path):
        if path not in directories:
            parent = directory(path.parent)
            key = "D" + uuid.uuid5(COMPONENT_NAMESPACE, path.as_posix().lower()).hex
            ref = ET.SubElement(fragment, "DirectoryRef", Id=parent)
            ET.SubElement(ref, "Directory", Id=key, Name=path.name)
            directories[path] = key
        return directories[path]

    for path in paths:
        identity = uuid.uuid5(COMPONENT_NAMESPACE, path.as_posix().lower())
        key = "F" + identity.hex
        component = ET.SubElement(group, "Component", Id=key, Guid=str(identity),
                                  Directory=directory(path.parent))
        ET.SubElement(component, "File", Id=key, Name=path.name,
                      Source=str(payload.joinpath(*path.parts)), KeyPath="no")
        ET.SubElement(component, "RegistryValue", Root="HKCU",
                      Key=r"Software\Starry\CLI\Installer\Files", Name=key,
                      Type="integer", Value="1", KeyPath="yes")
    for path, key in directories.items():
        if path == PurePosixPath("."):
            continue  # The PATH component owns cleanup of the install root.
        identity = uuid.uuid5(COMPONENT_NAMESPACE, "remove:" + path.as_posix().lower())
        component = ET.SubElement(group, "Component", Id="R" + identity.hex,
                                  Guid=str(identity), Directory=key)
        ET.SubElement(component, "RegistryValue", Root="HKCU",
                      Key=r"Software\Starry\CLI\Installer\Directories", Name=key,
                      Type="integer", Value="1", KeyPath="yes")
        ET.SubElement(component, "RemoveFolder", On="uninstall")
    ET.ElementTree(wix).write(output, encoding="utf-8", xml_declaration=True)


def build(release, output, wix):
    if not output.is_dir() or any(output.iterdir()):
        raise ValueError("output must be an existing empty directory")
    manifest_bytes = (release / "release-manifest.json").read_bytes()
    manifest = json.loads(manifest_bytes)
    version = manifest["version"]
    if (not re.fullmatch(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)", version)
            or any(int(part) > limit for part, limit in zip(version.split("."), (255, 255, 65535)))
            or manifest["releaseId"] != "v" + version or manifest["source"]["dirty"] is not False):
        raise ValueError("expected a clean stable release with an MSI-compatible version")
    checksums = {}
    for line in (release / "SHA256SUMS").read_text(encoding="ascii").splitlines():
        digest, name = line.split()
        if not re.fullmatch(r"[0-9a-f]{64}", digest) or name in checksums:
            raise ValueError("invalid release checksum list")
        checksums[name] = digest
    with tempfile.TemporaryDirectory(prefix="starry-cli-msi-") as tmp:
        staging = Path(tmp)
        installers = []
        for arch, platform in ARCHES.items():
            prefix = f"starry-cli-windows-{arch}"
            archive = prefix + ".tar.gz"
            payload = staging / prefix
            files = extract_payload(release / archive, checksums[archive], prefix, payload)
            if (payload / "release-manifest.json").read_bytes() != manifest_bytes:
                raise ValueError(f"release manifest mismatch: {archive}")
            source = staging / (prefix + ".wxs")
            author_payload(source, payload, files)
            installer = staging / f"{prefix}-{version}.msi"
            subprocess.run([wix, "build", "-arch", platform, "-pdbtype", "none",
                            "-d", f"ReleaseVersion={version}", "-o", str(installer),
                            str(Path(__file__).with_name("windows-installer.wxs").resolve()),
                            str(source)], cwd=staging, check=True)
            installers.append(installer)
        sums = []
        for installer in installers:
            with installer.open("rb") as stream:
                sums.append(f"{hashlib.file_digest(stream, 'sha256').hexdigest()}  {installer.name}\n")
            shutil.copyfile(installer, output / installer.name)
        (output / "SHA256SUMS-MSI").write_text("".join(sums), encoding="ascii", newline="\n")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release", type=Path, help="verified output from package-release.sh")
    parser.add_argument("output", type=Path, help="existing empty output directory")
    parser.add_argument("--wix", default="wix", help="WiX 5 executable path (default: wix on PATH)")
    args = parser.parse_args()
    wix = shutil.which(args.wix)
    if wix is None:
        parser.error(f"WiX executable not found: {args.wix}")
    build(args.release.resolve(), args.output.resolve(), str(Path(wix).resolve()))
