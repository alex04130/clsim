"""Exercise discovery, sweeps, raw traces and resume in a temporary module."""

import json
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import pandas as pd


def test(root):
    for pattern in ("*.go", "go.mod", "*.py"):
        for source in Path(".").glob(pattern):
            shutil.copyfile(source, root / source.name)
    (root / "configs").mkdir()
    config = json.loads(Path("configs/home.json").read_bytes())
    config["algos"] = [{"name": "base", "cls": "Local", "args": {"ttl": 8}}]
    path = root / "configs/home.json"
    path.write_text(json.dumps(config), encoding="utf8")
    # A new file with no mention in the scenario or the runner.
    (root / "probe.go").write_text(
        """
package main
func init() {
    Register("BatchProbe", func(a Args) Algo {
        return &RandK{a.Base(), a.I("width",1), a.I("r",0), 0.01}
    })
}
""",
        encoding="utf8",
    )

    def run(out, *options, fail=False):
        result = subprocess.run(
            [
                sys.executable,
                "start.py",
                "--seeds",
                "3",
                "--start",
                "1",
                "--details",
                "4",
                "-o",
                out,
                *options,
            ],
            cwd=root,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
        )
        if (result.returncode != 0) != fail:
            raise AssertionError(result.stdout.decode(errors="replace"))
        return result.stdout

    def read(out, mode, table):
        files = sorted((root / out / mode / "home/L0").glob(f"part_*/{table}.csv.gz"))
        return pd.concat([pd.read_csv(f) for f in files], ignore_index=True)

    assert b"BatchProbe" in run("dry", "--dry-run")
    assert not (root / "dry").exists()
    run("a", "-j", "4", "--chunk", "2")
    saved = root / "a/solo/home/L0/part_000001_2/runs.csv.gz"
    stamp = saved.stat().st_mtime_ns
    run("a", "-j", "1", "--chunk", "2", "--skip-summary")
    assert saved.stat().st_mtime_ns == stamp
    run("b", "-j", "1", "--chunk", "3", "--skip-summary")
    for mode in ["solo", "mixed"]:
        a = read("a", mode, "runs")
        pd.testing.assert_frame_equal(a, read("b", mode, "runs"), check_exact=True)
        assert set(a[a.algo == "BatchProbe"].seed) == {1, 2, 3}
        summary = pd.read_csv(root / "a" / mode / "data/all_metrics.csv.gz")
        assert set(summary.algo) == set(a.algo)
        assert "BatchProbe" in set(
            pd.read_csv(root / "a" / mode / "data/paired.csv.gz").A
        )
        messages = read("a", mode, "messages")
        columns = ["algo", "seed"]
        counts = (
            messages[messages.reach == 1]
            .groupby(columns)[["delivered", "ack_on_time", "tx"]]
            .sum()
        )
        assert (
            counts.values
            == a.set_index(columns)
            .loc[counts.index, ["delivered", "ack_on_time", "data_tx"]]
            .values
        ).all()
        if mode == "mixed":
            assert not messages.duplicated(["seed", "ev"]).any()
            sizes = messages.groupby(["seed", "algo"]).size().unstack(fill_value=0)
            assert ((sizes.max(axis=1) - sizes.min(axis=1)) <= 1).all()
    config["algos"].append(
        {"cls": "BatchProbe", "args": {"r": 5}, "grid": {"width": [1, 2]}}
    )
    path.write_text(json.dumps(config), encoding="utf8")
    assert b"changed" in run("a", "--chunk", "2", fail=True)
    run("grid", "--configured-only", "--ttls", "2", "5", "--chunk", "2")
    table = pd.read_csv(root / "grid/solo/data/load_curves.csv")
    assert set(table.algo) == {"base", "BatchProbe,width=1", "BatchProbe,width=2"}
    assert len(table) == 6
    heat = pd.read_csv(root / "grid/solo/data/heatmap.csv")
    assert set(heat.algo) == set(table.algo)
    raw = read("grid", "solo", "runs")
    for row in heat.itertuples():
        rows = raw[raw.algo == row.algo]
        expected = rows[rows[row.metric] >= row.threshold].groupby("seed").ttl.min()
        assert len(expected) == row.hits
        if row.hits:
            assert abs(expected.mean() - row.mean_ttl) < 1e-8
    run("single", "--algos", "Local", "--modes", "mixed")
    assert set(read("single", "mixed", "runs").algo) == {"base"}
    print(
        "PASS: registry discovery, resume, workers, raw traces, mixed balance, custom grids, TTL thresholds and selection."
    )


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        test(Path(tmp))
