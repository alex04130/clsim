"""Build batch plans from the compiled registry and scenario JSON."""

import json
from itertools import product
from pathlib import Path


def roster(config, registered, selected=None, configured_only=False):
    names = {name.lower(): name for name in registered}
    requested = {s.lower() for s in selected or []}
    if missing := requested - names.keys():
        raise ValueError(f"Unregistered algorithms: {sorted(missing)}")
    entries = list(config.get("algos", []))

    def key(entry):
        return entry["cls"].split(":")[-1].lower()

    present = {key(e) for e in entries}
    if configured_only:
        if missing := requested - present:
            raise ValueError(f"Not configured: {sorted(missing)}")
    else:
        # Give newly registered classes the same hop budget as their peers
        # when the scenario defines one common TTL.
        ttls = {(e.get("args") or {}).get("ttl", 16) for e in entries}
        common = {"ttl": ttls.pop()} if len(ttls) == 1 else {}
        entries.extend(
            {"cls": name, "args": common}
            for name in registered
            if name.lower() not in present
        )
    seen = set()
    out = []
    for entry in entries:
        cls = key(entry)
        if requested and cls not in requested:
            continue
        if cls not in names:
            raise ValueError(f"Unknown class {cls}")
        base = entry.get("name") or names[cls]
        grid = entry.get("grid") or {}
        axes = sorted(grid)
        if any(not isinstance(v, list) or not v for v in grid.values()):
            raise ValueError(f"Empty or invalid grid for {base}")
        for values in product(*(grid[k] for k in axes)):
            args = {**(entry.get("args") or {}), **dict(zip(axes, values))}
            name = base + "".join(
                f",{k}={json.dumps(v, ensure_ascii=False, sort_keys=True)}"
                for k, v in zip(axes, values)
            )
            if name in seen:
                raise ValueError(f"Duplicate instance name: {name}")
            seen.add(name)
            out.append(dict(name=name, cls=names[cls], args=args))
    if not out:
        raise ValueError("No algorithms selected")
    return out


def plan(case, mode, scale, registered, options):
    c = json.loads(Path("configs", case + ".json").read_text(encoding="utf8"))
    if options.ttls and any("ttl" in (x.get("grid") or {}) for x in c.get("algos", [])):
        raise ValueError("Choose either grid.ttl or --ttls")
    policies = roster(c, registered, options.algos, options.configured_only)
    c.pop("algos", None)
    c.pop("seeds", None)
    c.update(mix=mode, rate=c["rate"] * scale)
    deadline = (
        options.deadline if options.deadline is not None else min(8, c.get("drain", 30))
    )
    if not 0 < deadline <= c.get("drain", 30):
        raise ValueError(f"{case}: deadline must be positive and no greater than drain")
    groups = []
    for ttl in options.ttls or [None]:
        entries = []
        for p in policies:
            args = p["args"].copy()
            if ttl is not None:
                args["ttl"] = ttl
            for k, lo in [("ttl", 1), ("r", 0)]:
                if k in args and (
                    type(args[k]) is not int or not lo <= args[k] <= 32767
                ):
                    raise ValueError(f"Invalid {k} for {p['name']}")
            entries.append({**p, "args": args})
        if mode == "solo":
            groups.extend(dict(algos=[p]) for p in entries)
        else:
            groups.append(dict(algos=entries))
    return dict(scenario=case, config=c, groups=groups, deadline=deadline)
