#!/usr/bin/env python3
"""Enforce Chinese/English README parity and validate repo-local links.

Checks, in order:
  1. Both README.md (zh) and README.en.md (en) exist.
  2. Section structure matches: same number and order of `##` / `###` headings.
  3. Block-level structure matches: fenced code blocks and tables are paired
     one-to-one (counts must be equal).
  4. Every repo-local relative link resolves to an existing file.
  5. Each file links to its counterpart at the top (language switch).

Anchors, http(s) and mailto targets are skipped on purpose: no network access,
and translated headings produce different anchors by definition.

Run from the repo root: python3 scripts/check-docs-parity.py
"""
import os
import posixpath
import re
import sys

ZH = "README.md"
EN = "README.en.md"

HEADING = re.compile(r"^(#{2,3})\s+(.+?)\s*$", re.M)
FENCE = re.compile(r"^```", re.M)
LINK = re.compile(r"(!?\[[^\]]*\]\()([^)\r\n]+)(\))")
SCHEME = re.compile(r"^[a-zA-Z][a-zA-Z0-9+.-]*:")
TABLE_SEP = re.compile(r"^\s*\|[\s:|-]+\|\s*$", re.M)


def read(path):
    with open(path, encoding="utf-8") as fh:
        return fh.read()


def headings(text):
    return [(len(m.group(1)), m.group(2)) for m in HEADING.finditer(text)]


def fences(text):
    # Each code block contributes two fence markers.
    return len(FENCE.findall(text))


def tables(text):
    return len(TABLE_SEP.findall(text))


def dest_of(raw):
    dest = raw.strip()
    if dest.startswith("<"):
        m = re.match(r"<([^>]*)>", dest)
        dest = m.group(1) if m else dest[1:]
    return re.split(r'\s+"', dest)[0]


def check_links(path, text):
    errors = []
    for m in LINK.finditer(text):
        dest = dest_of(m.group(2))
        if not dest or dest.startswith(("#", "/", "//")) or SCHEME.match(dest):
            continue
        target = dest.split("#")[0].strip()
        if not target:
            continue
        resolved = posixpath.normpath(
            posixpath.join(posixpath.dirname(path), target)
        )
        if not os.path.exists(resolved):
            line = text[: m.start()].count("\n") + 1
            errors.append(f"{path}:{line}: broken relative link -> {dest}")
    return errors


def check_switch(zh_text, en_text):
    errors = []
    if "(README.en.md)" not in zh_text:
        errors.append(f"{ZH}: missing link to {EN} (language switch)")
    if "(README.md)" not in en_text:
        errors.append(f"{EN}: missing link to {ZH} (language switch)")
    return errors


def main():
    if not os.path.exists(ZH) or not os.path.exists(EN):
        print(f"missing file: {ZH if not os.path.exists(ZH) else EN}")
        return 1

    zh_text, en_text = read(ZH), read(EN)
    errors = []

    zh_h, en_h = headings(zh_text), headings(en_text)
    if len(zh_h) != len(en_h):
        errors.append(
            f"heading count differs: zh={len(zh_h)} en={len(en_h)}"
        )
        for i, (a, b) in enumerate(zip(zh_h, en_h)):
            if a[0] != b[0]:
                errors.append(
                    f"  heading #{i + 1} level differs: zh={a[0]} en={b[0]}"
                )
    else:
        for i, (a, b) in enumerate(zip(zh_h, en_h)):
            if a[0] != b[0]:
                errors.append(
                    f"heading #{i + 1} level differs: zh='{a[1]}' en='{b[1]}'"
                )

    if fences(zh_text) != fences(en_text):
        errors.append(
            f"code block count differs: zh={fences(zh_text) // 2} en={fences(en_text) // 2}"
        )
    if tables(zh_text) != tables(en_text):
        errors.append(
            f"table count differs: zh={tables(zh_text)} en={tables(en_text)}"
        )

    errors += check_links(ZH, zh_text)
    errors += check_links(EN, en_text)
    errors += check_switch(zh_text, en_text)

    if errors:
        print(f"\n{len(errors)} problem(s):")
        for e in errors:
            print("  - " + e)
        return 1

    print(
        f"docs parity OK: {len(zh_h)} headings, "
        f"{fences(zh_text) // 2} code blocks, {tables(zh_text)} tables"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
