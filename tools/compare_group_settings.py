#!/usr/bin/env python3
"""Compare bounded Groups Settings probe JSONL without hiding field differences."""

import argparse
import json
from pathlib import Path


def read_cases(path):
    cases = {}
    for line in Path(path).read_text().splitlines():
        case = json.loads(line)
        name = case["case"]
        if name in cases:
            raise ValueError(f"duplicate case {name!r} in {path}")
        cases[name] = case
    return cases


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("local")
    parser.add_argument("live")
    args = parser.parse_args()
    local, live = read_cases(args.local), read_cases(args.live)
    differences = []
    for name in sorted(local.keys() | live.keys()):
        if name not in local or name not in live:
            differences.append((name, "case", name in local, name in live))
            continue
        for field in ("status", "reason", "message"):
            if local[name].get(field) != live[name].get(field):
                differences.append((name, field, local[name].get(field), live[name].get(field)))
        left_checks, right_checks = local[name].get("checks", {}), live[name].get("checks", {})
        for field in sorted(left_checks.keys() | right_checks.keys()):
            if left_checks.get(field) != right_checks.get(field):
                differences.append((name, "check:" + field, left_checks.get(field), right_checks.get(field)))
        left, right = local[name].get("readback", {}), live[name].get("readback", {})
        for field in sorted(left.keys() | right.keys()):
            if left.get(field) != right.get(field):
                differences.append((name, field, left.get(field), right.get(field)))
        left, right = local[name].get("response", {}), live[name].get("response", {})
        for field in sorted(left.keys() | right.keys()):
            if left.get(field) != right.get(field):
                differences.append((name, "response:" + field, left.get(field), right.get(field)))
    print(f"Compared {len(local)} local and {len(live)} live cases; {len(differences)} differences")
    for name, field, left, right in differences:
        print(f"{name} / {field}: local={left!r}, live={right!r}")
    return 1 if differences else 0


if __name__ == "__main__":
    raise SystemExit(main())
