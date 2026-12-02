#!/usr/bin/env python3
"""Generate response-field contracts from official Google discovery documents."""

import argparse
import json
from pathlib import Path
from urllib.request import urlopen

SOURCES = {
    "directory": "https://admin.googleapis.com/$discovery/rest?version=directory_v1",
    "groupssettings": "https://groupssettings.googleapis.com/$discovery/rest?version=v1",
    "reports": "https://admin.googleapis.com/$discovery/rest?version=reports_v1",
    "datatransfer": "https://admin.googleapis.com/$discovery/rest?version=datatransfer_v1",
    "cloudidentity": "https://cloudidentity.googleapis.com/$discovery/rest?version=v1",
    "sheets": "https://sheets.googleapis.com/$discovery/rest?version=v4",
}


def shape(api, field):
    if "$ref" in field:
        return {"ref": api + ":" + field["$ref"]}
    if field.get("type") == "array":
        return {"items": shape(api, field["items"])}
    if "properties" in field:
        return {"fields": {key: shape(api, value) for key, value in field["properties"].items()}}
    if "additionalProperties" in field:
        return {"map": shape(api, field["additionalProperties"])}
    return {}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cache-dir", type=Path)
    args = parser.parse_args()
    result = {"sources": {}, "schemas": {}, "routes": []}
    for api, url in SOURCES.items():
        cache = args.cache_dir / (api + "-discovery.json") if args.cache_dir else None
        if cache and cache.exists():
            document = json.loads(cache.read_text())
        else:
            with urlopen(url, timeout=30) as response:
                document = json.load(response)
        result["sources"][api] = {"url": url, "revision": document["revision"]}
        for name, schema in document["schemas"].items():
            result["schemas"][api + ":" + name] = shape(api, schema)
        if api == "directory":
            # Discovery leaves Aliases.aliases items untyped. Both modeled
            # Directory alias collections emit the Directory Alias resource.
            result["schemas"]["directory:Aliases"]["fields"]["aliases"]["items"] = {
                "ref": "directory:Alias",
            }

        def walk(resources):
            for resource in resources.values():
                for method in resource.get("methods", {}).values():
                    if "$ref" not in method.get("response", {}):
                        continue
                    template = method["path"]
                    if api != "directory" or "{+orgUnitPath}" not in template:
                        template = method.get("flatPath", template)
                    path = document.get("servicePath", "") + template
                    result["routes"].append({
                        "method": method["httpMethod"],
                        "path": "/" + path.lstrip("/"),
                        "schema": api + ":" + method["response"]["$ref"],
                    })
                walk(resource.get("resources", {}))

        walk(document.get("resources", {}))
    destination = Path(__file__).resolve().parents[1] / "internal" / "responsefields" / "contracts.json"
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_text(json.dumps(result, sort_keys=True, separators=(",", ":")) + "\n")
    print(f"Generated {len(result['routes'])} routes and {len(result['schemas'])} schemas")


if __name__ == "__main__":
    main()
