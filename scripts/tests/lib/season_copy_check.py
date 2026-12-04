#!/usr/bin/env python3
"""Check that site copy agrees with web/site/assets/season-frost-27.json.

Emits one TAB-separated row per check: "<1|0>\t<label>\t<detail>".
Everything checked is derived from the season file, so moving the season means
editing one file and this gate keeps the pages honest.
"""
import json
import re
import sys
from pathlib import Path

MON_SHORT = {
    "01": "Jan", "02": "Feb", "03": "Mar", "04": "Apr", "05": "May", "06": "Jun",
    "07": "Jul", "08": "Aug", "09": "Sep", "10": "Oct", "11": "Nov", "12": "Dec",
}
MON_LONG = {
    "01": "January", "02": "February", "03": "March", "04": "April", "05": "May",
    "06": "June", "07": "July", "08": "August", "09": "September", "10": "October",
    "11": "November", "12": "December",
}
# Pages that carry season copy. winter.js drives the first two, frost-hash.js the third.
PAGES = ("web/site/index.html", "web/site/explorer-lite.html", "web/site/frost-hash-27.html")

rows = []


def row(ok, label, detail=""):
    rows.append(("1" if ok else "0", label, detail))


def day_month(iso, names):
    m = re.match(r"^(\d{4})-(\d{2})-(\d{2})$", iso)
    if not m:
        return None
    return "%d %s" % (int(m.group(3)), names[m.group(2)])


def main(root_arg):
    root = Path(root_arg)
    season = json.loads((root / "web/site/assets/season-frost-27.json").read_text("utf-8"))

    opens, closes = season["opens"], season["closes"]
    ceiling = int(season["ceiling_hmc"])
    envelopes = season["envelopes"]
    targets = season["targets"]

    # 1. The money adds up. A ceiling that disagrees with its own envelopes is a
    #    promise the operator cannot keep.
    env_sum = sum(int(e["budget_hmc"]) for e in envelopes)
    row(env_sum == ceiling, "envelope budgets sum to the ceiling",
        "sum %d != ceiling %d" % (env_sum, ceiling))

    # 2. Per-target first-blood prices must fit the first-blood envelope exactly.
    fb = next((e for e in envelopes if e["id"] == "first-blood"), None)
    if fb:
        priced = sum(int(t.get("bounty_hmc", 0)) for t in targets if not t.get("first_blood"))
        row(priced == int(fb["budget_hmc"]), "first-blood target prices fit their envelope",
            "targets %d != envelope %d" % (priced, int(fb["budget_hmc"])))
    else:
        row(False, "first-blood envelope present", "no envelope with id=first-blood")

    # 3. Every open target carries a price, so no page has to fall back to a guess.
    missing = [t["id"] for t in targets
               if not t.get("first_blood") and not isinstance(t.get("bounty_hmc"), int)]
    row(not missing, "every open target carries bounty_hmc", ",".join(missing))

    # 4. Prose must not contradict the machine-readable rate. These are the counts
    #    a reader acts on, and they were wrong in exactly this way before.
    words = {
        20: "twenty", 25: "twenty-five", 30: "thirty", 35: "thirty-five", 40: "forty",
        50: "fifty",
    }
    bad = []
    for e in envelopes:
        m = re.search(r"up to (\d+)\b", e.get("rate", ""))
        if not m:
            continue
        want = words.get(int(m.group(1)))
        if not want:
            continue
        for other, spelled in words.items():
            if other != int(m.group(1)) and ("up to %s people" % spelled) in e.get("copy", ""):
                bad.append("%s: rate says %s, copy says %s" % (e["id"], m.group(1), spelled))
    row(not bad, "envelope prose matches its own rate", "; ".join(bad))

    # 5. The opening card in winter.js is the season's first date.
    winter = (root / "web/site/assets/winter.js").read_text("utf-8")
    m = re.search(r"\{id:'opening',date:'([0-9-]+)'", winter)
    row(bool(m) and m.group(1) == opens, "winter.js opening card uses the season's open date",
        "card %s != opens %s" % (m.group(1) if m else "?", opens))

    # 6. The built-in envelope fallback must carry the live numbers. It renders
    #    whenever the fetch fails, so a stale copy quietly publishes old terms.
    stale = []
    for e in envelopes:
        total = "{:,} HMC".format(int(e["budget_hmc"]))
        if json.dumps(e["name"], ensure_ascii=False) not in winter:
            stale.append("%s: name missing from fallback" % e["id"])
            continue
        if json.dumps(total) not in winter:
            stale.append("%s: fallback lacks %s" % (e["id"], total))
        if json.dumps(e["rate"], ensure_ascii=False) not in winter:
            stale.append("%s: fallback lacks rate %r" % (e["id"], e["rate"]))
    row(not stale, "winter.js envelope fallback matches the season file", "; ".join(stale))

    # 7. No page may carry a season date that the file does not say. Checked as a
    #    ban on every *other* day-month pair in the season's months, which catches
    #    a moved season without this gate knowing the new date.
    short_ok = {day_month(opens, MON_SHORT), day_month(closes, MON_SHORT)}
    long_ok = {day_month(opens, MON_LONG), day_month(closes, MON_LONG)}
    months = {opens[5:7], closes[5:7]}
    wrong = []
    for rel in PAGES:
        p = root / rel
        if not p.exists():
            continue
        text = p.read_text("utf-8")
        for mm in months:
            for names, allowed in ((MON_SHORT, short_ok), (MON_LONG, long_ok)):
                name = names[mm]
                for found in re.finditer(r"(\d{1,2}) (%s)\b" % name, text):
                    label = "%d %s" % (int(found.group(1)), name)
                    if label not in allowed:
                        wrong.append("%s: %s" % (rel, label))
    row(not wrong, "no page states a season date the file does not",
        "; ".join(sorted(set(wrong))))

    # 8. The ceiling as written in copy, including the meta description a link
    #    preview shows, must be the real one.
    pretty = "{:,} HMC".format(ceiling)
    off = []
    for rel in PAGES:
        p = root / rel
        if not p.exists():
            continue
        text = p.read_text("utf-8")
        for found in re.finditer(r"([0-9][0-9,]{2,}) HMC ceiling", text):
            if found.group(1) != "{:,}".format(ceiling):
                off.append("%s: %s HMC ceiling" % (rel, found.group(1)))
    row(not off, "stated ceiling matches the season file (%s)" % pretty, "; ".join(off))

    # 9. Every page must request the same build of a season script. The re-pricing
    #    bumped index.html's cache-buster and missed explorer-lite.html, which would
    #    have kept serving the old prices to anyone with the file already cached.
    seen = {}
    for rel in PAGES:
        p = root / rel
        if not p.exists():
            continue
        for found in re.finditer(r"assets/(winter|frost-hash)\.js\?v=([A-Za-z0-9]+)", p.read_text("utf-8")):
            seen.setdefault(found.group(1), {}).setdefault(found.group(2), []).append(rel)
    split = []
    for script, versions in seen.items():
        if len(versions) > 1:
            split.append("%s.js: %s" % (script, ", ".join(
                "%s in %s" % (v, "/".join(Path(x).name for x in pages))
                for v, pages in sorted(versions.items()))))
    row(not split, "pages agree on the season script build", "; ".join(split))

    for status, label, detail in rows:
        print("%s\t%s\t%s" % (status, label, detail))
    return 1 if any(s == "0" for s, _, _ in rows) else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else "."))
