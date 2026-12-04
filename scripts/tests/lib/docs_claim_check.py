#!/usr/bin/env python3
"""Match claims across Markdown line wraps.

A forbidden claim written as one sentence is routinely re-wrapped by an editor
into two lines, which makes a line-oriented grep miss it. Paragraphs are joined
before matching, so "HMS is not deployed on the\nhub" reads the same as the
one-line form.

Usage: docs_claim_check.py forbid|require <regex> <file> [file ...]
  forbid:  exit 1 and print each match (file + first line of the paragraph)
  require: exit 1 when no file matches
"""
import re
import sys
from pathlib import Path


def paragraphs(text):
    """Yield (first_line_number, joined_text) per blank-line-separated block."""
    line_no = 1
    for block in re.split(r"\n[ \t]*\n", text):
        joined = re.sub(r"\s+", " ", block).strip()
        if joined:
            yield line_no, joined
        line_no += block.count("\n") + 2


def main(argv):
    if len(argv) < 4:
        print(__doc__, file=sys.stderr)
        return 2
    mode, pattern, files = argv[1], argv[2], argv[3:]
    rx = re.compile(pattern, re.IGNORECASE)

    hits = []
    for name in files:
        p = Path(name)
        if not p.exists():
            continue
        for line_no, para in paragraphs(p.read_text("utf-8")):
            m = rx.search(para)
            if m:
                start = max(0, m.start() - 40)
                hits.append("%s:%d: ...%s..." % (name, line_no, para[start:m.end() + 40]))

    if mode == "forbid":
        for h in hits[:3]:
            print(h)
        return 1 if hits else 0
    if mode == "require":
        return 0 if hits else 1
    print("unknown mode %r" % mode, file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
