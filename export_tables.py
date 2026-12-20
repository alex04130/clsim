"""Merge per-load tables into plot-ready data, with no rendering."""

import csv
import gzip
import json
import sys
from pathlib import Path


def export(root, manifest):
    columns = [
        "mode",
        "scenario",
        "rate",
        "algo",
        "k",
        "r",
        "ttl",
        "deadline_s",
        "delivery",
        "delivery_ci95",
        "ack_deadline",
        "p95",
        "tx_per_del",
    ]
    for mode in ["solo", "mixed"]:
        groups = [
            root / v["key"] / "tables"
            for v in manifest["sets"]
            if v["key"].startswith(mode + "/")
        ]
        if not groups:
            continue
        output = root / mode / "data"
        output.mkdir(exist_ok=True)
        for src, dst in [
            ("metrics.csv", "all_metrics.csv.gz"),
            ("metrics.csv", "load_curves.csv"),
            ("heatmap.csv", "heatmap.csv"),
            ("paired.csv.gz", "paired.csv.gz"),
            ("convergence.csv.gz", "convergence.csv.gz"),
        ]:
            parts = [d / src for d in groups if (d / src).is_file()]
            if not parts:
                continue
            final = output / dst
            tmp = output / (dst + ".tmp")
            dst_open = gzip.open if dst.endswith(".gz") else open
            src_open = gzip.open if src.endswith(".gz") else open
            with dst_open(tmp, "wt", encoding="utf8", newline="") as out:
                writer = csv.writer(out)
                header = None
                for path in parts:
                    with src_open(path, "rt", encoding="utf8", newline="") as f:
                        rows = csv.reader(f)
                        fields = next(rows)
                        if header is None:
                            header = fields
                            writer.writerow(
                                columns if dst == "load_curves.csv" else header
                            )
                        if header != fields:
                            raise ValueError(path)
                        if dst == "load_curves.csv":
                            # Keep a compact view with one row per instance and load.

                            ix = [fields.index(c) for c in columns]
                            for row in rows:
                                writer.writerow([row[i] for i in ix])
                        else:
                            writer.writerows(rows)
            tmp.replace(final)


if __name__ == "__main__":
    root = Path(sys.argv[1])
    export(root, json.loads((root / "manifest.json").read_text()))
