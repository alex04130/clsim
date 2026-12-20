# clsim

**English** · [简体中文](README.zh-CN.md)

clsim is a discrete-event simulator for comparing packet forwarding strategies across wired, wireless, and satellite links. The Go engine uses only the standard library. An optional Python runner automates parameter sweeps and statistical analysis.

A phone switches from Wi-Fi to cellular while a sensor can reach the network only over LoRa. How often would sending a second copy get a message through? How much extra queueing delay would it cause? Replay the same topology and traffic with different strategies, then compare delivery, latency, and the cost of data packets, acknowledgments (ACKs), and routing traffic.

## Quick start

Install Go 1.22 or later and run these commands from the repository root.

```sh
go run . check
go run . run configs/home.json -j 4 -msgs -o results/home
```

The first command checks delay calculations, link failures, retries, and routing convergence. The second runs Local, Dijkstra, and RandK on four seeds each. Open `results/home/summary.csv` and compare the delivery ratio (`delivery`) with data transmissions per delivered message (`tx_per_del`) and 95th-percentile delivery delay (`p95`).

Use `go build .` to build a standalone binary, `go test ./...` to run the tests, and `go run . run -h` to list command-line options.

## Choose a network

| Config | Scenario | What to look for |
| --- | --- | --- |
| [home](configs/home.json) | A home LAN, mobile devices, sensors, and a server | Which paths can carry large packets given each link's MTU? |
| [random](configs/random.json) | Randomly generated LANs and mobile nodes | How do eight strategies handle the same traffic? |
| [outage](configs/outage.json) | Intermittent LAN-wide outages | How do OSPF detection intervals affect recovery time and control traffic? |
| [extreme](configs/extreme.json) | A fixed sensor-to-server flow with satellite and cellular routes | How do slow links affect timeouts, retries, and ACK latency? |

Time is in seconds and sizes are in bytes. After a five-second warm-up, the simulator generates Poisson arrivals at an average of `rate` messages per second. New arrivals stop at time `T`. The network continues running for another `drain` seconds. Each message carries a payload drawn uniformly from `sizes` plus a 24-byte header. Set `pair` to the source and destination node IDs, or omit it to draw two distinct nodes at random.

### Compare strategies

- `solo` gives each strategy a separate network. Match individual traffic events across strategies using the same seed and event ID.
- `each` sends one copy per strategy in the same network, in random order and 0.25 seconds apart by default. Adding strategies increases the total load.
- `random` assigns each arrival to one randomly chosen strategy. All strategies share bandwidth.
- `mixed` shuffles the strategies at the start of each round and gives each one arrival in turn. Their message counts differ by at most one.

```sh
go run . run configs/outage.json -mix random -start 20 -seeds 8 -j 4 -o results/shared
```

This runs seeds 20 through 27 with up to four concurrent simulations. Without `-o`, results go to `results/<config>_<mode>_go`. Reusing an output directory overwrites CSV files with the same names.

## Write a forwarding strategy

RandK in [mine.go](mine.go) samples up to `k` outgoing links uniformly without replacement at each hop. Add this object to a configuration's `algos` array to compare three fanout values.

```json
{
  "name": "sample",
  "cls": "RandK",
  "args": {"ttl": 8, "r": 1, "to": 2},
  "grid": {"k": [1, 2, 3]}
}
```

1. Define a struct in the same Go package, embed `Base`, and call `Register` in `init()` to register its constructor. Set `cls` to the registered name. Give each instance a unique `name` so its results stay separate.
2. In `Forward(c, r)`, inspect `c.Cands` and call `c.Pick(link)` for each outgoing link you want to use. The simulator checks estimated link availability, MTU, and buffer space and excludes the previous hop. Picking no links drops the packet.
3. Optionally implement `Retry(n, ttl)`. Return the TTL for this attempt, the timeout in seconds, and whether to send. The first attempt has `n = 0`. The example retries once if no ACK arrives within two seconds. The default implementation in `Base` sends only once.

See [algo.go](algo.go) for the interfaces. [baseline.go](baseline.go) provides Local, Static, Dijkstra, DijkstraK, and Flood. Static uses the initial topology. The Dijkstra variants can read the current global network state. [ospf.go](ospf.go) implements a simplified single-area OSPF model with a fast preset and optional equal-cost multipath routing (ECMP).

## Run batches

Add a Go file implementing `Algo` at the repository root and call `Register` in `init()`. The [Python runner](start.py) rebuilds the simulator and reads its registry through `clsim list`. New strategies join batch runs automatically. A single `clsim run` uses only the instances in the JSON file.

With Python 3.10 or later, install the analysis dependencies, preview the plan, then run a batch.

```sh
python -m pip install -r requirements.txt
python start.py --dry-run
python start.py --seeds 20 --chunk 5 -j 4 -o data/demo
```

The defaults are the `home` scenario, both `solo` and `mixed` modes, and four seeds per setting. The runner preserves `args`, `name`, and `grid` for configured instances. It adds one instance of each remaining registered class using its constructor defaults. If the configured instances share an initial TTL, the added instances inherit it.

Use `grid` to specify ranges for custom parameters. Each combination becomes a separate instance. In `mixed` mode, all these instances compete for bandwidth.

| Task | Command |
| --- | --- |
| Run selected classes in isolation | `python start.py --algos Local RandK --modes solo -o data/subset` |
| Run only the instances listed in JSON | `python start.py --configured-only -o data/configured` |
| Sweep TTL values | `python start.py grid --ttls 2 4 8 --cases home random` |
| Scale the scenario's arrival rate | `python start.py load --loads 0.5 1 2 --cases outage` |
| Preview all TTL and load combinations | `python start.py full --cases home random outage extreme --dry-run` |
| Run Go checks and Python end-to-end tests | `python start.py check` |

By default, `grid` sweeps TTLs 1–12, `load` multiplies the arrival rate by 1, 0.5, 2, and 4, and `full` combines both sweeps. To compare instances across the same TTL values, use `--ttls` and remove `ttl` from the JSON `grid`. Add `--details 2` to save individual messages for seed IDs below 2. The default delivery and ACK deadline is the smaller of eight seconds and `drain`. Override it with `--deadline`.

**Resume an interrupted run by repeating the command.** The runner checks the plan, engine, and completed chunks before skipping verified work. You can change `-j`. Use a new output directory after changing code, strategies, configuration, seed range, or chunk size. Run only one batch process per output directory.

### Batch results

Under `data/demo`, start with `solo/data/load_curves.csv` and `mixed/data/load_curves.csv`. Each directory also contains `all_metrics.csv.gz` with means across seeds, standard deviations, 95% t-interval half-widths, and pooled metrics. Plans and raw data live under `<mode>/<scenario>/L<index>/`. Each `part_*` directory holds compressed CSVs for one chunk of seeds. The `tables/` directory contains summaries and latency tail distributions for that load.

- `paired.csv.gz` compares each instance with the first instance in the plan at matching TTLs and seeds. The `delta_pp` column gives A minus B in percentage points. Strategies on a shared network can receive different messages even when their seeds match.
- `heatmap.csv` summarizes the lowest sampled TTL that meets a target. A seed is eligible only if it has a valid observation at every sampled TTL.
- `first_0`, `first_1`, and `first_2` count messages first delivered on the initial attempt, first retry, and second retry, respectively. `first_3plus` combines the third and all subsequent retries.

Use `--skip-summary` to collect data without third-party Python packages. After installing the dependencies, recompute summaries with `python summarize.py data/demo --reference Local --thresholds 0.8 0.95`. The `--reference` option takes an instance name.

## Read single-run results

| File | One row per | Key fields |
| --- | --- | --- |
| `runs.csv` | Strategy instance and seed | Reachable messages (`n`), unreachable messages (`unreach`), delivery ratio (`delivery`), ACK ratio (`acked`) |
| `summary.csv` | Strategy instance | Means across seeds, delivery delay percentiles, transmission cost, and control traffic |
| `msgs.csv` | Message, with `-msgs` enabled | Event ID, endpoints, delivery and ACK delays, attempts, and drop reason |

Delivery and ACK ratios include only messages with a path in the initial topology that can carry the packet. Delay percentiles use successful deliveries only. The simulator computes percentiles per seed and then averages them. Count network-wide reporting traffic (`ctl_Bps`) once per shared network. The `proto_Bps` field measures each routing protocol's own control traffic.

The bandwidth, jitter, and loss values in [world.go](world.go) are simulation parameters. The simulator models links through queues and events, with simplified radio behavior and OSPF exchanges.

## License

[MIT](LICENSE)
