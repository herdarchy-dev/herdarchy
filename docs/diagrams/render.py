"""Render the README diagram with D2 v0.12.1."""

import base64
from copy import deepcopy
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


def layout_user_avatar(board):
    """Keep the human avatar square and position its caption below it."""
    encoded = base64.b64encode(b"user").decode()
    user = board.find(f"svg:g[@class='{encoded}']", NS)
    image = user.find("svg:g[@class='shape']/svg:image", NS)
    label = user.find("svg:text", NS)
    size = float(image.get("width"))
    center_y = float(image.get("y")) + float(image.get("height")) / 2
    image.set("height", f"{size:g}")
    image.set("y", f"{center_y - size / 2:g}")
    label.set("y", f"{center_y + size / 2 + 22:g}")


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


def diagram_group(board, identifier):
    """Find a top-level D2 group by its encoded diagram ID."""
    encoded = base64.b64encode(identifier.encode()).decode()
    matches = [
        group for group in board.findall("svg:g", NS)
        if encoded in group.get("class", "").split()
    ]
    if len(matches) != 1:
        raise ValueError(f"Expected one D2 group for {identifier}")
    return matches[0]


def phase_board(boards, caption):
    matches = [
        board for board in boards
        if diagram_group(board, "phase").find("svg:text", NS).text == caption
    ]
    if len(matches) != 1:
        raise ValueError(f"Expected one D2 board for {caption}")
    return matches[0]


def motion_properties(element):
    return dict(
        declaration.split(":", 1)
        for declaration in element.get("style", "").split(";")
        if declaration.startswith("--d2-icon-")
    )


def synchronize_worker_arrivals(root, boards):
    """Show the next board's Working state at each first packet arrival.

    D2 v0.12.1 uses a fixed hold time for all boards. Reuse its generated
    travel times and film clock rather than hard-code per-edge delays.
    """
    assign = phase_board(boards, "Leads assign scoped tasks")
    execute = phase_board(boards, "Workers execute in parallel")
    rules = []
    for worker, lead in (
        ("worker-a", "lead-a"),
        ("worker-b", "lead-a"),
        ("worker-c", "lead-b"),
    ):
        edge = diagram_group(assign, f"herdr.({lead} &lt;-&gt; {worker})[0]")
        clock = edge.find(".//svg:g[@class='d2-icon-tour-clock']", NS)
        if clock is None:
            raise ValueError(f"Missing animated connection for {worker}")
        props = motion_properties(clock)
        start, travel, hold, film = (
            float(props[f"--d2-icon-{name}"])
            for name in ("start", "transit", "hold", "film")
        )
        trips = clock.findall(".//svg:g[@class='d2-icon-trips']/svg:g", NS)
        first_departure = min(
            float(motion_properties(trip)["--d2-icon-origin"])
            for trip in trips
        )
        arrival_time = first_departure + travel
        if not 0 < arrival_time < hold or not start + arrival_time < film:
            raise ValueError(f"Unexpected packet timing for {worker}")
        arrival = 100 * (start + arrival_time) / film

        idle = diagram_group(assign, f"herdr.{worker}")
        working = deepcopy(diagram_group(execute, f"herdr.{worker}"))
        idle_rect = idle.find("svg:g[@class='shape']/svg:rect", NS)
        working_rect = working.find("svg:g[@class='shape']/svg:rect", NS)
        if any(
            idle_rect.get(attr) != working_rect.get(attr)
            for attr in ("x", "y", "width", "height")
        ) or working.findall(".//*[@id]"):
            raise ValueError(f"Cannot safely reuse the Working node for {worker}")

        # Both the board and these state switches use the same film duration.
        # With discrete keyframes there is no blink or intermediate overlap.
        for node, state, before, after in (
            (idle, "idle", 1, 0),
            (working, "working", 0, 1),
        ):
            name = f"herdarchy-{worker}-{state}-arrival"
            node.set("data-herdarchy-arrival-state", state)
            node.set("opacity", str(before))
            node.set("style", f"animation:{name} {film:g}s steps(1,end) infinite")
            rules.append(
                f"@keyframes {name}{{0%{{opacity:{before}}}"
                f"{arrival:.12g}%,100%{{opacity:{after}}}}}"
            )
        assign.insert(list(assign).index(idle) + 1, working)

    rules.append(
        "@media(prefers-reduced-motion:reduce){"
        "[data-herdarchy-arrival-state]{animation:none!important}}"
    )
    ET.SubElement(root, f"{{{SVG_NS}}}style").text = "\n".join(rules)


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
        root = tree.getroot()
        boards = root.find("svg:svg", NS).findall("svg:g", NS)
        for board in boards:
            layout_user_avatar(board)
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
        synchronize_worker_arrivals(root, boards)
        tree.write(
            DIRECTORY / "orchestration.svg", encoding="utf-8", xml_declaration=True
        )


if __name__ == "__main__":
    main()
