"""Render the README diagram with D2 v0.12.1."""

import base64
from pathlib import Path
import subprocess
import tempfile
import xml.etree.ElementTree as ET

DIRECTORY = Path(__file__).resolve().parent
SVG_NS = "http://www.w3.org/2000/svg"
NS = {"svg": SVG_NS}
ICON_SIZE = 24
ICON_GAP = 4
LOGO_SIZE = 22
LOGO_GAP = 7


def layout_spinner(node, moving, image, icon):
    """Center the role name and the combined status/spinner row."""
    rect = node.find("svg:g[@class='shape']/svg:rect", NS)
    label = node.find("svg:text", NS)
    role, status = label.findall("svg:tspan", NS)
    still = node.find("svg:g[@data-d2-still]/svg:image", NS)

    x, y, width, height = (
        float(rect.get(name)) for name in ("x", "y", "width", "height")
    )
    center = x + width / 2
    # D2 places the original label and icon with the same horizontal inset.
    # Recover the measured label width from that geometry.
    inset = x + width - float(image.get("x")) - float(image.get("width"))
    label_width = 2 * (float(label.get("x")) - x - inset)

    label.set("x", f"{center:g}")
    role.set("x", f"{center:g}")
    status.set("x", f"{center - (ICON_SIZE + ICON_GAP) / 2:g}")

    # Align the spinner with the second line rather than the whole node.
    line_spacing = float(status.get("dy"))
    icon_x = center + (label_width + ICON_GAP - ICON_SIZE) / 2
    icon_y = y + height / 2 + line_spacing / 2 - ICON_SIZE / 2

    # Browsers freeze animation in nested SVG <image> resources. Inline the
    # animated icon but retain D2's static, reduced-motion counterpart.
    svg = ET.fromstring(icon)
    for element in (svg, still):
        for name, value in (
            ("x", icon_x),
            ("y", icon_y),
            ("width", ICON_SIZE),
            ("height", ICON_SIZE),
        ):
            element.set(name, f"{value:g}")
    moving.remove(image)
    moving.append(svg)


def center_user(board):
    """Undo the outer grid's vertical cell stretch for the user box."""

    def role_rect(key):
        encoded = base64.b64encode(key.encode()).decode()
        for node in board.findall("svg:g", NS):
            if encoded in node.get("class", "").split():
                return node.find("svg:g[@class='shape']/svg:rect", NS)
        raise ValueError(f"Missing role rectangle: {key}")

    user = role_rect("user")
    meta = role_rect("herdr.meta")
    height = float(meta.get("height"))
    center_y = float(user.get("y")) + float(user.get("height")) / 2
    user.set("y", f"{center_y - height / 2:g}")
    user.set("height", f"{height:g}")


def add_herdr_logo(board, logo_uri):
    """Attach the official logo to the runtime boundary's heading."""
    encoded = base64.b64encode(b"herdr").decode()
    group = board.find(f"svg:g[@class='{encoded}']", NS)
    rect = group.find("svg:g[@class='shape']/svg:rect", NS)
    label = group.find("svg:text", NS)
    x = float(rect.get("x")) + 9
    y = float(label.get("y")) - LOGO_SIZE / 2 - 6
    label.set("x", f"{float(label.get('x')) + LOGO_SIZE + LOGO_GAP + 3:g}")
    ET.SubElement(
        group,
        f"{{{SVG_NS}}}image",
        {
            "href": logo_uri,
            "x": f"{x:g}",
            "y": f"{y:g}",
            "width": str(LOGO_SIZE),
            "height": str(LOGO_SIZE),
        },
    )


def main():
    version = subprocess.check_output(["d2", "--version"], text=True).strip()
    if version != "v0.12.1":
        raise SystemExit(f"Expected D2 v0.12.1, found {version}")

    icon = (DIRECTORY / "working-spinner.svg").read_bytes()
    icon_uri = "data:image/svg+xml;base64," + base64.b64encode(icon).decode()
    logo = (DIRECTORY / "herdr-logo.svg").read_bytes()
    logo_uri = "data:image/svg+xml;base64," + base64.b64encode(logo).decode()
    ET.register_namespace("", SVG_NS)
    ET.register_namespace("xlink", "http://www.w3.org/1999/xlink")

    with tempfile.TemporaryDirectory() as tmp:
        output = Path(tmp) / "orchestration.svg"
        subprocess.run(
            ["d2", "orchestration.d2", str(output)], cwd=DIRECTORY, check=True
        )
        tree = ET.parse(output)
        for board in tree.getroot().find("svg:svg", NS).findall("svg:g", NS):
            center_user(board)
            add_herdr_logo(board, logo_uri)
        count = 0
        for node in tree.findall(".//svg:g", NS):
            moving = node.find("svg:g[@data-d2-moving]", NS)
            if moving is None:
                continue
            image = moving.find("svg:image", NS)
            if image is not None and image.get("href") == icon_uri:
                layout_spinner(node, moving, image, icon)
                count += 1
        if not count:
            raise SystemExit("D2 output did not contain the animated spinner")
        tree.write(
            DIRECTORY / "orchestration.svg", encoding="utf-8", xml_declaration=True
        )


if __name__ == "__main__":
    main()
