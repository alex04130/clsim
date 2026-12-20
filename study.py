"""Generate plans, collect in restartable chunks, and optionally summarize."""

import argparse
import hashlib
import json
import math
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

from design import plan


def sig(path):
    with path.open("rb") as fp:
        h = hashlib.sha256()
        for b in iter(lambda: fp.read(1024 * 1024), b""):
            h.update(b)
        return h.hexdigest()


def encoded(data):
    return json.dumps(data, indent=2, allow_nan=False).encode("utf8")


def stamp(path, data):
    tmp = path.with_suffix(".writing")
    tmp.write_bytes(encoded(data))
    tmp.replace(path)


def check(output, signature):
    meta = output / "done.json"
    if not meta.exists():
        return None
    record = json.loads(meta.read_text())
    if record["id"] != signature:
        raise ValueError("changed batch settings, choose another -o directory")
    expected = {"runs.csv.gz", "tails.csv.gz"}
    if signature[2] < signature[4]:
        expected.add("messages.csv.gz")
    if set(record["files"]) != expected:
        raise ValueError("Incomplete batch: " + str(output))
    for name, digest in record["files"].items():
        if sig(output / name) != digest:
            raise ValueError("corrupt output: " + str(output / name))
    return record


def parse_args():
    cases = sorted(p.stem for p in Path("configs").glob("*.json"))
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument(
        "preset",
        choices=["check", "batch", "grid", "load", "full"],
        default="batch",
        nargs="?",
    )
    p.add_argument("-o", type=Path, help="output root, default data/PRESET")
    p.add_argument("--seeds", type=int, default=4)
    p.add_argument("--start", type=int, default=0)
    p.add_argument("--chunk", type=int, default=10)
    p.add_argument(
        "--details",
        type=int,
        default=0,
        help="raw message records for seed IDs below this limit",
    )
    p.add_argument("-j", type=int, default=min(16, os.cpu_count() or 1))
    p.add_argument(
        "--cases",
        nargs="+",
        choices=cases,
        default=["home"] if "home" in cases else cases,
    )
    p.add_argument(
        "--modes", nargs="+", choices=["solo", "mixed"], default=["solo", "mixed"]
    )
    p.add_argument("--algos", nargs="+", help="select registered classes by name")
    p.add_argument(
        "--configured-only",
        action="store_true",
        help="omit classes missing from the JSON",
    )
    p.add_argument("--ttls", nargs="+", type=int, help="override TTL for each policy")
    p.add_argument(
        "--loads", nargs="+", type=float, help="multipliers of the configured rate"
    )
    p.add_argument(
        "--deadline", type=float, help="delivery and ACK deadline in seconds"
    )
    p.add_argument(
        "--dry-run",
        "--plan-only",
        action="store_true",
        help="build and show plans without collecting",
    )
    p.add_argument("--skip-summary", action="store_true")
    a = p.parse_args()
    a.o = a.o or Path("data", a.preset)
    if a.ttls is None and a.preset in ("grid", "full"):
        a.ttls = list(range(1, 13))
    if a.ttls:
        a.ttls.sort()
    if a.loads is None:
        a.loads = [1, 0.5, 2, 4] if a.preset in ("load", "full") else [1]
    if min(a.j, a.seeds, a.chunk) <= 0 or min(a.start, a.details) < 0:
        p.error("invalid range or worker count")
    if any(not math.isfinite(x) or x <= 0 for x in a.loads):
        p.error("loads must be finite and positive")
    if any(len(v) != len(set(v)) for v in [a.modes, a.cases, a.loads, a.ttls or []]):
        p.error("duplicate selections")
    return a


def run(a, exe):
    registered = json.loads(subprocess.check_output([str(exe), "list"]))
    print("Registered:", ", ".join(registered), flush=True)
    root = a.o.resolve()
    inputs = sorted(Path(".").glob("*.go")) + [
        Path("go.mod"),
        Path("design.py"),
        Path("study.py"),
        exe,
    ]
    identity = hashlib.sha256(b"".join(x.read_bytes() for x in inputs)).hexdigest()
    plans = {}
    specs = []
    for case in a.cases:
        for mode in a.modes:
            for level, scale in enumerate(a.loads):
                doc = plan(case, mode, scale, registered, a)
                key = f"{mode}/{case}/L{level}"
                file = root / key / "plan.json"
                plans[file] = doc
                rows = sum(len(g["algos"]) for g in doc["groups"])
                names = list(
                    dict.fromkeys(x["name"] for g in doc["groups"] for x in g["algos"])
                )
                print(
                    f"{key} rate={doc['config']['rate']:g}: {', '.join(names)}",
                    flush=True,
                )
                digest = hashlib.sha256(encoded(doc)).hexdigest()
                specs.append(
                    dict(
                        key=key,
                        rate=doc["config"]["rate"],
                        jobs=len(doc["groups"]),
                        rows=rows,
                        digest=digest,
                    )
                )
    manifest = dict(
        profile=a.preset,
        start=a.start,
        seeds=a.seeds,
        chunk=a.chunk,
        details=a.details,
        engine=identity,
        sets=specs,
    )
    mf = root / "manifest.json"
    jobs = sum(v["jobs"] for v in specs) * a.seeds
    print(
        f"{jobs:,} simulations, {sum(v['rows'] for v in specs) * a.seeds:,} seed-policy rows",
        flush=True,
    )
    if a.dry_run:
        return
    if not a.skip_summary:
        import importlib.util

        if any(
            importlib.util.find_spec(name) is None
            for name in ["pandas", "numpy", "scipy"]
        ):
            sys.exit("Install requirements.txt or use --skip-summary")
    if mf.exists() and json.loads(mf.read_bytes()) != manifest:
        raise ValueError("Settings or code changed. Use another output folder.")
    for file, doc in plans.items():
        if file.exists() and file.read_bytes() != encoded(doc):
            raise ValueError(f"Plan conflict at {file}")
    for file, doc in plans.items():
        file.parent.mkdir(parents=True, exist_ok=True)
        if not file.exists():
            stamp(file, doc)
    if not mf.exists():
        stamp(mf, manifest)
    total_time = done = size = 0
    for v in specs:
        d = root / v["key"]
        for first in range(a.start, a.start + a.seeds, a.chunk):
            n = min(a.chunk, a.start + a.seeds - first)
            dest = d / f"part_{first:06d}_{n}"
            signature = [identity, v["digest"], first, n, a.details]
            record = check(dest, signature)
            if record is None:
                if dest.exists():
                    raise ValueError(f"unexpected incomplete folder {dest}")
                tmp = Path(tempfile.mkdtemp(prefix=".partial-", dir=d))
                started = time.perf_counter()
                try:
                    subprocess.run(
                        [
                            str(exe),
                            "collect",
                            "-plan",
                            str(d / "plan.json"),
                            "-start",
                            str(first),
                            "-seeds",
                            str(n),
                            "-j",
                            str(a.j),
                            "-details",
                            str(a.details),
                            "-o",
                            str(tmp),
                        ],
                        check=True,
                    )
                    record = dict(
                        id=signature,
                        seconds=time.perf_counter() - started,
                        workers=a.j,
                        files={x.name: sig(x) for x in tmp.glob("*.gz")},
                    )
                    stamp(tmp / "done.json", record)
                    tmp.rename(dest)
                finally:
                    if tmp.exists():
                        shutil.rmtree(tmp)
            total_time += record["seconds"]
            done += n * v["jobs"]
            size += sum(x.stat().st_size for x in dest.glob("*.gz"))
            print(
                f"{v['key']} seeds {first}..{first + n - 1} | {record['seconds']:.2f}s | {done / jobs:.1%} of simulations",
                flush=True,
            )
    print(
        f"{total_time:.1f} recorded seconds, {size / 1e6:.1f} MB compressed", flush=True
    )
    if not a.skip_summary:
        subprocess.run([sys.executable, "summarize.py", str(root)], check=True)
