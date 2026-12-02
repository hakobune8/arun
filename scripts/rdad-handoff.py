#!/usr/bin/env python3
"""Convert the portable ARUN RDAD handoff between Markdown and JSON."""

import argparse
import json
from pathlib import Path
import re
import sys

FORMAT_VERSION = 1
RDAD_VERSION = "0.4+d9eafbbbbf86c76a125555b9c2eb214dbbe736f2"
DRAFT_VERSION = "0.4-draft+6252c2f5b624b61ac754f458523a97691df8ceb3"
SECTIONS = ("Goal", "Scope", "Baseline", "Authority", "Gates", "Evidence", "Repository", "Completion")
TITLE = "# RDAD handoff"
VERSION_LINES = re.compile(r"Format version: (\d+)\nRDAD version: (\S+)")
SECTION_HEADING = "## (" + "|".join(SECTIONS) + ")"
SECTION_START = re.compile(r"(?m)^" + SECTION_HEADING + r"\n\n")
RESERVED_HEADING = re.compile(r"(?m)^" + SECTION_HEADING + "$")


def check_version(format_version, rdad_version):
    if type(format_version) is not int or format_version != FORMAT_VERSION:
        raise ValueError("Unsupported handoff format version")
    if rdad_version not in (RDAD_VERSION, DRAFT_VERSION):
        raise ValueError("Unsupported RDAD version")


def check_fields(data, fields, label):
    if not isinstance(data, dict):
        raise ValueError(f"{label} must be an object")
    missing = [field for field in fields if field not in data]
    if missing:
        raise ValueError(f"Missing {label}: {', '.join(missing)}")
    if data.keys() - set(fields):
        raise ValueError(f"Unknown field in {label}")


def make_handoff(sections, rdad_version):
    check_fields(sections, SECTIONS, "section")
    for name in SECTIONS:
        body = sections[name]
        if not isinstance(body, str) or not body.strip():
            raise ValueError(f"Section {name} must contain Markdown text")
        if "\r" in body or "\0" in body or RESERVED_HEADING.search(body):
            raise ValueError(f"Section {name} contains a reserved heading or unsupported character")
    return {
        "formatVersion": FORMAT_VERSION,
        "rdadVersion": rdad_version,
        "sections": {name: sections[name] for name in SECTIONS},
    }


def from_markdown(markdown):
    header, separator, content = markdown.partition("\n\n## ")
    title, newline, versions = header.partition("\n\n")
    match = VERSION_LINES.fullmatch(versions)
    if title != TITLE or not newline or not match:
        raise ValueError("Expected the RDAD handoff title and version lines")
    check_version(int(match[1]), match[2])
    if not separator:
        return make_handoff({}, match[2])
    content = "## " + content
    positions = list(SECTION_START.finditer(content))
    if not positions or positions[0].start() != 0:
        raise ValueError("Expected a handoff section heading followed by a blank line")
    sections = {}
    for index, heading in enumerate(positions):
        name = heading[1]
        if name in sections:
            raise ValueError(f"Duplicate section: {name}")
        next_index = index + 1
        last = next_index == len(positions)
        boundary = len(content) if last else positions[next_index].start()
        body = content[heading.end():boundary]
        ending = "\n" if last else "\n\n"
        if not body.endswith(ending):
            raise ValueError(f"Missing newline after section: {name}")
        sections[name] = body[:-len(ending)]
    return make_handoff(sections, match[2])


def unique_object(pairs):
    result = {}
    for name, value in pairs:
        if name in result:
            raise ValueError("Duplicate field in JSON")
        result[name] = value
    return result


def to_markdown(raw_json):
    data = json.loads(raw_json, object_pairs_hook=unique_object)
    check_fields(data, ("formatVersion", "rdadVersion", "sections"), "handoff")
    check_version(data["formatVersion"], data["rdadVersion"])
    sections = make_handoff(data["sections"], data["rdadVersion"])["sections"]
    header = f"{TITLE}\n\nFormat version: {FORMAT_VERSION}\nRDAD version: {data['rdadVersion']}"
    return "\n\n".join([header] + [f"## {name}\n\n{body}" for name, body in sections.items()]) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("direction", choices=("to-json", "to-markdown"))
    parser.add_argument("source", type=Path, help="UTF-8 input file (output is written to stdout)")
    args = parser.parse_args()
    try:
        raw = args.source.read_bytes().decode("utf-8")
        if args.direction == "to-json":
            converted = json.dumps(from_markdown(raw), indent=2, ensure_ascii=False) + "\n"
        else:
            converted = to_markdown(raw)
        output = converted.encode("utf-8")
    except (OSError, ValueError) as err:
        parser.exit(1, f"RDAD handoff: {err}\n")
    sys.stdout.buffer.write(output)


if __name__ == "__main__":
    main()
