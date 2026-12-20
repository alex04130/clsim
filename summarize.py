"""Reduce seed batches without loading the whole sweep. No plotting."""

import argparse
import json
from pathlib import Path

import numpy as np
import pandas as pd
from scipy.stats import t

from export_tables import export
from study import check, sig

BASE = "mode scenario rate algo k r ttl deadline_s".split()
METRICS = "delivery ack_deadline acked delivery_deadline del_before_stop ack_before_stop gave_up tx_per_del dups hops attempts p50 p95 p99 p999 ack_p50 ack_p95 ack_p99 ctl_Bps proto_Bps".split()
METRICS += [
    f"{key}_{i}"
    for i in ("0", "1", "2", "3plus")
    for key in ("started", "first", "share", "through", "yield")
]
COUNTS = "offered n unreach delivered ack_count del_on_time ack_on_time del_pre_stop ack_pre_stop giveups data_tx ack_tx dup_count hop_sum attempt_count".split()
COMPARE = ["delivery", "ack_deadline", "ack_before_stop"]


def save(df, path):
    tmp = path.with_name(path.name + ".writing")
    df.to_csv(
        tmp,
        index=False,
        compression={"method": "gzip", "compresslevel": 2}
        if path.suffix == ".gz"
        else None,
        float_format="%.10g",
    )
    tmp.replace(path)


def div(x, y):
    return np.divide(
        x,
        y,
        out=np.full(np.broadcast_shapes(np.shape(x), np.shape(y)), np.nan),
        where=np.asarray(y) > 0,
    )


def moments(n, s, ss):
    mean = div(s, n)
    sd = np.sqrt(div(np.maximum(0, ss - mean * s), n - 1))
    conf = sd * t.ppf(0.975, np.maximum(n - 1, 1)) / np.sqrt(np.maximum(n, 1))
    return mean, sd, conf


def aggregate(root, manifest, item, thresholds, marks, reference):
    d = root / item["key"]
    if sig(d / "plan.json") != item["digest"]:
        raise ValueError("plan changed")
    total = manifest["seeds"]
    start = manifest["start"]
    size = manifest["chunk"]
    cols = item["rows"]
    shape = (cols, len(METRICS))
    valid = np.zeros(shape, int)
    sums = np.zeros(shape)
    sq = np.zeros(shape)
    totals = np.zeros((cols, len(COUNTS)), np.int64)
    # Each identifier appears exactly once in each seed. Ordered data allow
    # bounded-memory reductions and one-to-one matching of seed/TTL pairs.
    keys = None
    bounds = np.array(
        [0.0]
        + [10 ** (i + j / 24) for i in range(-4, 3) for j in range(24)]
        + [1000, np.inf]
    )
    tail = np.zeros((cols, 2, len(bounds)), np.int64)
    deltas = []
    byseed = []
    wall = 0
    used = 0
    for first in range(start, start + total, size):
        n = min(size, start + total - first)
        folder = d / f"part_{first:06d}_{n}"
        rec = check(
            folder, [manifest["engine"], item["digest"], first, n, manifest["details"]]
        )
        if rec is None:
            raise ValueError("Missing batch " + str(folder))
        wall += rec["seconds"]
        used += sum(x.stat().st_size for x in folder.glob("*.gz"))
        x = pd.read_csv(
            folder / "runs.csv.gz",
            float_precision="round_trip",
            converters={"algo": str, "scenario": str},
        )
        assert len(x) == n * cols and np.array_equal(
            x.seed, np.repeat(np.arange(first, first + n), cols)
        )
        for c in ("k", "r"):
            x[c] = x[c].fillna(-1).astype(int)
        if keys is None:
            keys = x.iloc[:cols][BASE].copy()
            assert not keys.duplicated().any()
            index = pd.MultiIndex.from_frame(keys[["algo", "ttl"]])
            lookup = {a: i for i, a in enumerate(index)}
            assert len(lookup) == cols
            # Only compare thresholds over a common set of sampled TTL values.
            ttls = sorted(keys.ttl.unique())
            panel = keys[keys.ttl == ttls[0]].drop(columns="ttl").reset_index(drop=True)
            complete = [a for a in panel.algo if all((a, v) in lookup for v in ttls)]
            panel = panel[panel.algo.isin(complete)].reset_index(drop=True)
            idx = (
                np.array(
                    [[lookup[(a, v)] for v in ttls] for a in panel.algo], dtype=int
                )
                if len(ttls) > 1
                else []
            )
            target = np.array(thresholds)
            hshape = (len(panel), len(COMPARE), len(target))
            hits = np.zeros(hshape, int)
            eligible = np.zeros(hshape, int)
            minima = np.zeros(hshape)
            min2 = np.zeros(hshape)
            # Compare policy instances only at matching TTL and seed.
            baseline = reference or keys.algo.iloc[0]
            if baseline not in set(keys.algo):
                raise ValueError(f"Unknown reference instance: {baseline}")
            pairs = [
                (i, lookup[(baseline, ttl)])
                for i, (name, ttl) in enumerate(index)
                if name != baseline and (baseline, ttl) in lookup
            ]
            ia, ib = np.array(pairs, dtype=int).reshape(-1, 2).T
            pshape = (len(ia), len(COMPARE))
            pn = np.zeros(pshape, int)
            ps = np.zeros(pshape)
            ps2 = np.zeros(pshape)
        code = index.get_indexer(pd.MultiIndex.from_frame(x[["algo", "ttl"]]))
        assert np.array_equal(code, np.tile(np.arange(cols), n))
        assert (x.n + x.unreach == x.offered).all()
        assert (
            x[[f"first_{i}" for i in ("0", "1", "2", "3plus")]].sum(axis=1)
            == x.delivered
        ).all()
        assert (
            (x.ack_on_time <= x.del_on_time)
            & (x.del_on_time <= x.delivered)
            & (x.ack_count <= x.delivered)
            & (x.delivered <= x.n)
            & (x.ack_pre_stop <= x.ack_count)
        ).all()
        assert (x.delivery.isna() == x.n.eq(0)).all()
        vals = x[METRICS].to_numpy(float).reshape(n, cols, -1)
        lo = first - start
        for point in sorted(z for z in marks if lo < z <= lo + n):
            frame = keys.copy()
            frame["prefix_seeds"] = point
            for metric in COMPARE:
                j = METRICS.index(metric)
                part = vals[: point - lo, :, j]
                frame[metric] = div(
                    sums[:, j] + np.nansum(part, axis=0),
                    valid[:, j] + np.isfinite(part).sum(axis=0),
                )
            byseed.append(frame)
        valid += np.isfinite(vals).sum(axis=0)
        sums += np.nansum(vals, axis=0)
        sq += np.nansum(vals * vals, axis=0)
        totals += x[COUNTS].to_numpy(np.int64).reshape(n, cols, -1).sum(axis=0)
        y = x[COMPARE].to_numpy(float).reshape(n, cols, -1)
        if len(idx):
            m = y[:, idx, :]
            known = np.isfinite(m).all(axis=2)
            for it, threshold in enumerate(target):
                good = m >= threshold
                ok = good.any(axis=2) & known
                v = np.asarray(ttls, dtype=np.int64)[good.argmax(axis=2)] * ok
                hits[:, :, it] += ok.sum(axis=0)
                eligible[:, :, it] += known.sum(axis=0)
                minima[:, :, it] += v.sum(axis=0)
                min2[:, :, it] += (v * v).sum(axis=0)
        dv = 100 * (y[:, ia, :] - y[:, ib, :])
        # Checkpoints are nested prefixes of the seed range.
        for point in sorted({z for z in marks if lo < z <= lo + n} | {lo + n}):
            delta = dv[: point - lo]
            nn = pn + np.isfinite(delta).sum(axis=0)
            ss = ps + np.nansum(delta, axis=0)
            qq = ps2 + np.nansum(delta * delta, axis=0)
            if point in marks and len(ia):
                delta_mean, delta_sd, half = moments(nn, ss, qq)
                for j, metric in enumerate(COMPARE):
                    p = keys.iloc[ia].reset_index(drop=True).copy()
                    p["B"] = keys.algo.values[ib]
                    p["metric"] = metric
                    p["prefix_seeds"] = point
                    p["paired_n"] = nn[:, j]
                    p["delta_pp"] = delta_mean[:, j]
                    p["low95"] = delta_mean[:, j] - half[:, j]
                    p["high95"] = delta_mean[:, j] + half[:, j]
                    deltas.append(p.rename(columns={"algo": "A"}))
        pn, ps, ps2 = nn, ss, qq
        h = pd.read_csv(
            folder / "tails.csv.gz", converters={"algo": str, "scenario": str}
        )
        if len(h):
            codes = index.get_indexer(pd.MultiIndex.from_frame(h[["algo", "ttl"]]))
            assert (codes >= 0).all()
            u = h.upper_s.to_numpy()
            bins = np.searchsorted(bounds, u * (1 - 1e-10))
            assert np.allclose(bounds[bins], u, rtol=1e-9, atol=1e-12)
            np.add.at(
                tail,
                (codes, (h.kind == "ack").astype(int).to_numpy(), bins),
                h["count"].to_numpy(),
            )
    out = d / "tables"
    out.mkdir(exist_ok=True)
    mean, sd, ci = moments(valid, sums, sq)
    counts = pd.DataFrame(totals, columns=["sum_" + s for s in COUNTS])
    pooled = pd.DataFrame(
        {
            f"pooled_{k}": div(counts["sum_" + f], counts.sum_n)
            for k, f in [
                ("delivery", "delivered"),
                ("ack_deadline", "ack_on_time"),
                ("ack_before_stop", "ack_pre_stop"),
            ]
        }
    )
    pooled["pooled_tx_per_del"] = div(counts.sum_data_tx, counts.sum_delivered)

    def export(df, file):
        for col in ["k", "r"]:
            if col in df:
                df[col] = df[col].replace(-1, np.nan)
        save(df, out / file)

    export(
        pd.concat(
            [keys, counts, pooled]
            + [
                pd.DataFrame(v, columns=[c + s for c in METRICS])
                for v, s in [(mean, ""), (sd, "_sd"), (ci, "_ci95"), (valid, "_n")]
            ],
            axis=1,
        ),
        "metrics.csv",
    )
    if deltas:
        export(pd.concat(deltas, ignore_index=True), "paired.csv.gz")
    if byseed:
        export(pd.concat(byseed, ignore_index=True), "convergence.csv.gz")
    if len(idx):
        arr = []
        mu, sdev, hw = moments(hits, minima, min2)
        for i, metric in enumerate(COMPARE):
            for j, cut in enumerate(target):
                tab = panel.copy()
                tab["metric"] = metric
                tab["threshold"] = cut
                tab["eligible"] = eligible[:, i, j]
                tab["hits"] = hits[:, i, j]
                tab["hit_fraction"] = div(hits[:, i, j], eligible[:, i, j])
                tab["mean_ttl"] = mu[:, i, j]
                tab["sd_ttl"] = sdev[:, i, j]
                tab["ttl_ci95"] = hw[:, i, j]
                arr.append(tab)
        export(pd.concat(arr, ignore_index=True), "heatmap.csv")
    for j, kind in enumerate(["delivery", "ack"]):
        hist = tail[:, j]
        den = hist.sum(axis=1)
        assert np.array_equal(
            den, counts["sum_delivered" if j == 0 else "sum_ack_count"]
        )
        # Sparse step representation. An omitted bin has zero new arrivals.
        row, col = np.nonzero(hist)
        cdf = hist.cumsum(axis=1)
        frame = keys.iloc[row].reset_index(drop=True)
        frame["upper_s"] = bounds[col]
        frame["bin_count"] = hist[row, col]
        frame["observed"] = den[row]
        frame["ccdf"] = 1 - div(cdf[row, col], den[row])
        export(frame, "tail_" + kind + ".csv.gz")
    return [item["key"], total, item["jobs"] * total, cols * total, wall, used]


def main():
    p = argparse.ArgumentParser()
    p.add_argument("root", type=Path)
    p.add_argument("--thresholds", type=float, nargs="+", default=[0.8, 0.9, 0.95])
    p.add_argument(
        "--reference", help="reference instance name (default: first in each plan)"
    )
    a = p.parse_args()
    if not all(0 < z <= 1 for z in a.thresholds):
        p.error("invalid threshold")
    manifest = json.loads((a.root / "manifest.json").read_text())
    marks = {32, 100, 250, 500, 1000, 2000, 5000, 10000, manifest["seeds"]}
    log = []
    for item in manifest["sets"]:
        print("Checking", item["key"], flush=True)
        log.append(aggregate(a.root, manifest, item, a.thresholds, marks, a.reference))
    save(
        pd.DataFrame(
            log,
            columns=[
                "set",
                "seeds",
                "simulations",
                "rows",
                "wall_s",
                "compressed_bytes",
            ],
        ),
        a.root / "timing.csv",
    )
    export(a.root, manifest)


if __name__ == "__main__":
    main()
