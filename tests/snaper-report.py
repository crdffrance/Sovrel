#!/usr/bin/env python3
"""Check one homogeneous set of offline comparisons, then write CSV to stdout."""
import csv
import json
import math
from pathlib import Path
import re
from statistics import median
import sys


def report(sources, output, *, tolerance=None):
    builds = {}
    fixtures = set()
    trials = {}
    hashes = {}
    for source in sources:
        for line in Path(source).read_text().splitlines():
            row = json.loads(line)
            if row.get("restore", {}).get("diagnostics") is not None:
                raise ValueError("Keep diagnostics separate from timed results")
            fixtures.add(tuple(row.get(k, False) for k in (
                "platform", "client_filesystem", "files", "workers", "tiny_tree",
                "mixed", "loose_files", "client_volume", "reclaimed_fixture")))
            build = row["product"]
            sha = row["binary_sha256"]
            if not re.fullmatch("[0-9a-f]{64}", sha) or builds.setdefault(build, sha) != sha:
                raise ValueError("Binary changed during comparison")
            trial = trials.setdefault((build, row["trial"]), {})
            stage = row["stage"]
            if stage in trial:
                raise ValueError("Duplicate trial stage")
            trial[stage] = row
            if build != "snaper" and stage == "unchanged":
                stats = row["backup"]["stats"]
                if stats["read_bytes"] != 0 or stats["uploaded_content_bytes"] != 0:
                    raise ValueError("Unchanged source was reread or re-uploaded")
            if "restore" in row:
                digest = row["restored_sha256"]
                if not re.fullmatch("[0-9a-f]{64}", digest) or hashes.setdefault(stage, digest) != digest:
                    raise ValueError("Restored data mismatch")
    expected = {"candidate", "baseline", "snaper"}
    if "previous" in builds:
        expected.add("previous")
    if set(builds)=={"previous","candidate","snaper"}:
        expected=set(builds)
    if len(fixtures) != 1 or set(builds) != expected or len(set(builds.values())) != len(expected):
        raise ValueError("Expected one fixture with distinct binaries")
    stages = list(next(iter(trials.values())))
    reclaimed = next(iter(fixtures))[-1]
    suffix = [] if reclaimed else ["retouched"]
    if stages not in [["initial", "unchanged", f"changed-{n}pct", *suffix] for n in (1, 10, 50)]:
        raise ValueError("Invalid trial sequence")
    changed = stages[2]
    if (reclaimed and set(hashes)!={changed}) or set(hashes) not in ({changed}, set(stages)):
        raise ValueError("Missing restore checks")
    if {t for t in trials} != {(b, n) for b in builds for _, n in trials}:
        raise ValueError("Unbalanced trials")
    verified = [("full_verify" in trial[changed].get("restore", {}))
                for (build, _), trial in trials.items() if build != "snaper" and changed in trial]
    if (reclaimed or any(verified)) and not all(verified):
        raise ValueError("Incomplete full verification series")
    samples = {}
    for (build, _), trial in trials.items():
        if list(trial) != stages or {s for s in trial if "restore" in trial[s]} != set(hashes):
            raise ValueError("Incomplete trial")
        for stage, row in trial.items():
            items = {"backup": row["backup"]}
            if stage in hashes:
                items["restore"] = row["restore"]
            if stage == changed:
                items["selective"] = row["restore"]["selective"]
                if build != "snaper" and all(verified):
                    items["full_verify"] = row["restore"]["full_verify"]
            for name, item in items.items():
                sample = item["seconds"], item["cpu_seconds"], item["peak_rss_kib"] / 1024
                if any(not math.isfinite(x) or x < 0 for x in sample) or not sample[0] or not sample[2]:
                    raise ValueError("Invalid time or memory")
                samples.setdefault((stage, name, build), []).append(sample)
    if tolerance is not None:
        if not math.isfinite(tolerance) or tolerance < 0:
            raise ValueError("Invalid regression tolerance")
        reference = "previous" if "previous" in builds else "baseline"
        for (stage, operation, build), rows in samples.items():
            if build != "candidate":
                continue
            if len(rows) < 3:
                raise ValueError("Regression checks require at least three balanced trials")
            before = median(x[0] for x in samples[stage, operation, reference])
            after = median(x[0] for x in rows)
            if after > before * (1 + tolerance / 100):
                raise ValueError(f"{stage} {operation} slower than {reference} by {100*(after/before-1):.2f}%")
    writer = csv.writer(output)
    writer.writerow(["stage", "operation", "build", "runs", "median_s", "cpu_s", "peak_MiB", "min_s", "max_s"])
    for key, rows in sorted(samples.items()):
        elapsed, cpu, memory = zip(*rows)
        stats = median(elapsed), median(cpu), median(memory), min(elapsed), max(elapsed)
        writer.writerow([*key, len(rows), *(round(x, 4) for x in stats)])


if __name__ == "__main__":
    import argparse
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--max-regression-percent", type=float)
    parser.add_argument("sources", nargs="+")
    args = parser.parse_args()
    report(args.sources, sys.stdout, tolerance=args.max_regression_percent)
