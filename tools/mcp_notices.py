"""Collect license texts from the modules actually linked into starry-mcp."""
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent


def render():
    env = dict(os.environ, GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off")
    output = subprocess.check_output(
        ["go", "list", "-mod=readonly", "-deps", "-f",
         "{{if .Module}}{{.Module.Path}}|{{.Module.Dir}}{{end}}", "./cmd/starry-mcp"],
        cwd=ROOT, env=env, text=True)
    modules = {}
    for line in output.splitlines():
        if not line:
            continue
        name, directory = line.split("|", 1)
        if name != "github.com/allenvissong-source/starry-cli":
            modules[name] = Path(directory)
    parts = ["Starry MCP third-party components.\n\n",
             (ROOT / "THIRD_PARTY_NOTICES").read_text()]
    for name, directory in sorted(modules.items()):
        licenses = [directory / filename for filename in ("LICENSE", "LICENSE.txt", "LICENSE.md", "COPYING", "NOTICE")
                    if (directory / filename).is_file()]
        if not licenses:
            raise ValueError(f"Missing module license: {name}")
        parts.append(f"\n\n{'=' * 72}\n{name}\nhttps://{name}\n")
        for license_path in licenses:
            parts.append(f"\n{license_path.name}\n\n{license_path.read_text()}")
    return "".join(parts)


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("Usage: python3 tools/mcp_notices.py ABS_NEW_OUTPUT")
    with Path(sys.argv[1]).open("x") as stream:
        stream.write(render())
