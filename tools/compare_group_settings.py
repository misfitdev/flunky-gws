#!/usr/bin/env python3
"""Compare bounded Groups Settings probe JSONL without hiding field differences."""

import argparse
import json
from pathlib import Path


class Missing:
    def __repr__(self):
        return "<missing>"


MISSING = Missing()


def same_value(left, right):
    if type(left) is not type(right):
        return False
    if isinstance(left, dict):
        return left.keys() == right.keys() and all(
            same_value(value, right[key]) for key, value in left.items()
        )
    if isinstance(left, list):
        return len(left) == len(right) and all(
            same_value(a, b) for a, b in zip(left, right)
        )
    return left == right


def compare_fields(left, right, fields, prefix=""):
    for field in fields:
        a = left.get(field, MISSING)
        b = right.get(field, MISSING)
        if not same_value(a, b):
            yield prefix + field, a, b


def read_cases(path):
    cases = {}
    with Path(path).open(encoding="utf-8") as records:
        for line in records:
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
        left, right = local[name], live[name]
        for diff in compare_fields(left, right, ("status", "reason", "message")):
            differences.append((name, *diff))
        for section, prefix in (("checks", "check:"), ("readback", ""), ("response", "response:")):
            a, b = left.get(section, MISSING), right.get(section, MISSING)
            if isinstance(a, dict) and isinstance(b, dict):
                for diff in compare_fields(a, b, sorted(a.keys() | b.keys()), prefix):
                    differences.append((name, *diff))
            elif not same_value(a, b):
                differences.append((name, section, a, b))
    print(f"Compared {len(local)} local and {len(live)} live cases; {len(differences)} differences")
    for name, field, left, right in differences:
        print(f"{name} / {field}: local={left!r}, live={right!r}")
    return 1 if differences else 0


if __name__ == "__main__":
    raise SystemExit(main())
