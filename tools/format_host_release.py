"""Stage and verify the exact format host inputs for CLI release archives."""
import hashlib
import json
from pathlib import Path
import struct
import sys

TARGETS = tuple(f"{system}-{arch}" for system in ("darwin", "linux", "windows")
                for arch in ("amd64", "arm64"))
REQUIRED_TARGETS = frozenset({"darwin-arm64"})
NOTICES = "FORMAT_HOST_NOTICES"
CAPABILITIES = "file-capabilities.json"


def host_name(target):
    return "starry-format-host.exe" if target.startswith("windows-") else "starry-format-host"


def validate_target(data, target):
    system, arch = target.split("-")
    valid = False
    if system == "darwin" and len(data) >= 32 and data[:4] == b"\xcf\xfa\xed\xfe":
        cpu, _, kind = struct.unpack_from("<III", data, 4)
        valid = cpu == {"amd64": 0x01000007, "arm64": 0x0100000C}[arch] and kind == 2
    elif system == "linux" and len(data) >= 64 and data[:7] == b"\x7fELF\x02\x01\x01":
        kind, cpu = struct.unpack_from("<HH", data, 16)
        valid = cpu == {"amd64": 62, "arm64": 183}[arch] and kind in (2, 3)
    elif system == "windows" and len(data) >= 64 and data[:2] == b"MZ":
        offset, = struct.unpack_from("<I", data, 60)
        if offset >= 64 and offset + 26 <= len(data) and data[offset:offset + 4] == b"PE\0\0":
            cpu, = struct.unpack_from("<H", data, offset + 4)
            optional_size, flags, magic = struct.unpack_from("<HHH", data, offset + 20)
            valid = (cpu == {"amd64": 0x8664, "arm64": 0xAA64}[arch]
                     and magic == 0x20B and optional_size >= 112
                     and offset + 24 + optional_size <= len(data)
                     and flags & 0x0002 and not flags & 0x2000)
    if not valid:
        raise ValueError(f"{target}: format host executable does not match the target")


def read_inputs(directory, target):
    name = host_name(target)
    path = directory / target / name
    notices = path.with_name(name + ".NOTICES")
    present = path.exists() or path.is_symlink()
    has_notices = notices.exists() or notices.is_symlink()
    if not present:
        if target in REQUIRED_TARGETS or has_notices:
            raise ValueError(f"{target}: format host executable is missing: {name}")
        return None
    if not path.is_file() or not notices.is_file():
        raise ValueError(f"{target}: format host executable and license notices must be files")
    host_bytes, notice_bytes = path.read_bytes(), notices.read_bytes()
    if not notice_bytes.strip():
        raise ValueError(f"{target}: empty format host license notices")
    validate_target(host_bytes, target)
    return host_bytes, notice_bytes


def capabilities(target, inputs):
    result = {"fileImportExport": inputs is not None, "imagePreparation": inputs is not None,
              "mediaUpload": inputs is not None, "mediaDownload": True}
    if inputs is None:
        result["reason"] = "format_host_not_built_for_target"
    else:
        result.update(host=host_name(target), hostSha256=hashlib.sha256(inputs[0]).hexdigest(),
                      noticesSha256=hashlib.sha256(inputs[1]).hexdigest())
    return result


def capability_bytes(target, inputs):
    return (json.dumps(capabilities(target, inputs)) + "\n").encode()


def verify_archive(archive, prefix, target, inputs):
    def read(name):
        item = archive.getmember(f"{prefix}/{name}")
        if not item.isfile():
            raise ValueError(f"{target}: invalid archive member: {name}")
        return archive.extractfile(item).read(), item.mode

    if read(CAPABILITIES)[0] != capability_bytes(target, inputs):
        raise ValueError(f"{target}: format host capability declaration differs from build inputs")
    allowed = {CAPABILITIES}
    if inputs is not None:
        name = host_name(target)
        host, mode = read(name)
        if not mode & 0o111 or host != inputs[0] or read(NOTICES)[0] != inputs[1]:
            raise ValueError(f"{target}: packaged format host, permissions or notices differ from build inputs")
        allowed.update({name, NOTICES})
    return allowed, inputs is not None


def stage(directory, staging):
    if not directory.is_absolute() or not directory.is_dir():
        raise ValueError("STARRY_FORMAT_HOST_DIR must name an existing absolute directory")
    # Check required targets before creating any package directories.
    for target in (*sorted(REQUIRED_TARGETS), *(t for t in TARGETS if t not in REQUIRED_TARGETS)):
        inputs = read_inputs(directory, target)
        package = staging / f"starry-cli-{target}"
        package.mkdir()
        (package / CAPABILITIES).write_bytes(capability_bytes(target, inputs))
        if inputs is not None:
            path = package / host_name(target)
            path.write_bytes(inputs[0])
            path.chmod(0o755)
            (package / NOTICES).write_bytes(inputs[1])


if __name__ == "__main__":
    stage(Path(sys.argv[1]), Path(sys.argv[2]))
