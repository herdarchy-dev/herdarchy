"""Render the README diagram with D2 v0.12.1 and inline its animated icon."""

import base64
from pathlib import Path
import re
import subprocess
import tempfile
import xml.etree.ElementTree as ET

DIRECTORY = Path(__file__).resolve().parent
SVG_NS = "http://www.w3.org/2000/svg"


def main():
    version = subprocess.check_output(["d2", "--version"], text=True).strip()
    if version != "v0.12.1":
        raise SystemExit(f"Expected D2 v0.12.1, found {version}")

    icon = (DIRECTORY / "working-spinner.svg").read_bytes()
    icon_uri = "data:image/svg+xml;base64," + base64.b64encode(icon).decode()
    ET.register_namespace("", SVG_NS)

    # Browsers freeze animation in nested SVG <image> resources. Inline only
    # the original animated icon, leaving D2's reduced-motion image untouched.
    def inline(match):
        image = ET.fromstring(match.group())
        svg = ET.fromstring(icon)
        for attribute in ("x", "y", "width", "height"):
            svg.set(attribute, image.attrib[attribute])
        return ET.tostring(svg, encoding="unicode")

    with tempfile.TemporaryDirectory() as tmp:
        output = Path(tmp) / "orchestration.svg"
        subprocess.run(
            ["d2", "orchestration.d2", str(output)], cwd=DIRECTORY, check=True
        )
        rendered, count = re.subn(
            r'<image href="' + re.escape(icon_uri) + r'"[^>]*?/>',
            inline,
            output.read_text(),
        )
        if not count:
            raise SystemExit("D2 output did not contain the animated spinner")
        ET.fromstring(rendered)
        (DIRECTORY / "orchestration.svg").write_text(rendered)


if __name__ == "__main__":
    main()
