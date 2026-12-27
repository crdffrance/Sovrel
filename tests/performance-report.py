"""Check the paired benchmark evidence and write a Markdown CI summary."""
import json
from pathlib import Path
import statistics
import sys


def report(source):
    rows = [json.loads(line) for line in Path(source).read_text().splitlines()]
    stages = {row["stage"]: row for row in rows}
    initial = stages["initial"]
    candidate = initial["binary_sha256"]
    baseline = stages["paired-1"]["binary_sha256"]
    if candidate == baseline:
        raise ValueError("two different executables required")
    print("### Paired backups and cross-version restores")
    print()
    print("| Operation | v0.8.0 median (s) | Candidate median (s) | Time change |")
    print("|---|---:|---:|---:|")
    for name, prefix, count in (("Unchanged", "paired", 6), ("Full verify", "verify-all", 4),
                                ("Full restore", "restore-all", 4)):
        groups = {baseline: [], candidate: []}
        for i in range(1, count+1):
            stage = f"{prefix}-{i}"
            item = stages[stage]
            groups[item["binary_sha256"]].append(item["seconds"])
            if prefix == "restore-all" and stages[stage+"-checked"]["identical"] != initial["files"]:
                raise ValueError("restore content mismatch")
        if any(len(group) != count//2 for group in groups.values()):
            raise ValueError("unbalanced measurements")
        old, new = (statistics.median(values) for values in groups.values())
        print(f"| {name} | {old:.3f} | {new:.3f} | {100*(new/old-1):+.1f}% |")
    print()
    print("Time on shared runners is indicative. Missing checks or mismatches fail this job.")


if __name__ == "__main__":
    report(sys.argv[1])
