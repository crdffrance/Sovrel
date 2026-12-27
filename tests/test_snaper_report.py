"""Contract checks for the three-way report. No Docker or external tools."""
import csv
import io
import json
import runpy
import tempfile
import unittest
from pathlib import Path

report = runpy.run_path(str(Path(__file__).with_name("snaper-report.py")))["report"]


class ComparisonTests(unittest.TestCase):
    def make_rows(self):
        rows = []
        sample = dict(seconds=1.0, cpu_seconds=0.1, peak_rss_kib=1024)
        for n in (1, 2):
            for sha, product in enumerate(("baseline", "candidate", "snaper"), start=1):
                for stage in ("initial", "unchanged", "changed-10pct", "retouched"):
                    row = dict(product=product, files=3200, workers=4, trial=n, stage=stage,
                               platform="aarch64", client_filesystem="btrfs",
                               binary_sha256=str(sha)*64, backup=dict(sample, seconds=float(n)))
                    if stage == "unchanged" and product != "snaper":
                        row["backup"]["stats"] = dict(read_bytes=0, uploaded_content_bytes=0)
                    if stage == "changed-10pct":
                        row.update(restore=dict(sample, selective=sample.copy()), restored_sha256="b"*64)
                    rows.append(row)
        return rows

    def evaluate(self, rows, tolerance=None):
        output = io.StringIO()
        with tempfile.TemporaryDirectory() as work:
            path = Path(work) / "comparison.jsonl"
            path.write_text("".join(json.dumps(r)+"\n" for r in rows))
            report([path], output, tolerance=tolerance)
        return list(csv.DictReader(io.StringIO(output.getvalue())))

    def test_single_tree(self):
        rows = [r for r in self.make_rows() if r["stage"] != "retouched"]
        for r in rows:
            r["reclaimed_fixture"] = True
            if r["product"] == "baseline":
                r["product"] = "previous"
            if r["product"] != "snaper" and "restore" in r:
                r["restore"]["full_verify"] = r["restore"]["selective"].copy()
        self.assertEqual(len(self.evaluate(rows)), 17)
        rows[0]["reclaimed_fixture"] = False
        with self.assertRaisesRegex(ValueError, "one fixture"):
            self.evaluate(rows)

    def test_summary(self):
        rows = self.evaluate(self.make_rows())
        self.assertEqual(len(rows), 18)
        self.assertTrue(all(r["runs"] == "2" for r in rows))
        self.assertEqual({r["median_s"] for r in rows if r["operation"] == "backup"}, {"1.5"})

    def test_four_build_regression(self):
        rows = self.make_rows()
        rows += [dict(r, product="previous", binary_sha256="4"*64) for r in rows if r["product"] == "baseline"]
        for r in rows:
            if "restore" in r and r["product"] != "snaper":
                r["restore"] = dict(r["restore"], full_verify=r["restore"]["selective"].copy())
        with self.assertRaisesRegex(ValueError, "at least three"):
            self.evaluate(rows, 5)
        rows += [dict(r, trial=3) for r in rows if r["trial"] == 2]
        self.assertEqual(len(self.evaluate(rows, 5)), 27)
        for r in rows:
            if r["product"] == "candidate" and "restore" in r:
                r["restore"]["full_verify"]["seconds"] = 1.15
        with self.assertRaisesRegex(ValueError, "full_verify slower"):
            self.evaluate(rows, 5)
        del rows[2]["restore"]["full_verify"]
        with self.assertRaisesRegex(ValueError, "Incomplete full"):
            self.evaluate(rows)

    def test_invalid_inputs(self):
        for name, mutate in {
            "missing trial": lambda r: r.__delitem__(slice(-4, None)),
            "missing stage": lambda r: r.pop(),
            "duplicate": lambda r: r.append(r[-1]),
            "binary": lambda r: r[0].update(binary_sha256="a"*64),
            "different input": lambda r: r[0].update(mixed=True),
            "different data": lambda r: r[2].update(restored_sha256="c"*64),
            "read": lambda r: r[1]["backup"]["stats"].update(read_bytes=1),
            "upload": lambda r: r[1]["backup"]["stats"].update(uploaded_content_bytes=1),
            "diagnostics": lambda r: r[2]["restore"].update(diagnostics=[]),
            "invalid CPU": lambda r: r[2]["restore"]["selective"].update(cpu_seconds=float("nan")),
            "invalid time": lambda r: r[0]["backup"].update(seconds=-1),
            "missing restore": lambda r: r[2].pop("restore"),
        }.items():
            with self.subTest(case=name):
                rows = self.make_rows()
                mutate(rows)
                with self.assertRaises(ValueError):
                    self.evaluate(rows)


if __name__ == "__main__":
    unittest.main()
