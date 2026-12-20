# clsim

A discrete-event simulator for comparing packet forwarding strategies across wired, wireless and satellite links. The Go engine uses only the standard library. An optional Python runner automates parameter sweeps and statistical summaries.

在同一个网络里，手机可能从 Wi-Fi 切换到蜂窝网，传感器可能只能走 LoRa。多发一份数据能提高多少送达率？排队又会增加多少延迟？clsim 可以用相同的拓扑和流量回放不同策略，分别记录数据包、ACK 和路由协议的开销。

## 快速开始

安装 Go 1.22 或更高版本，在仓库根目录运行以下命令。

```sh
go run . check
go run . run configs/home.json -j 4 -msgs -o results/home
```

第一条命令检查时延计算、链路故障、重试和路由收敛。第二条命令让 Local、Dijkstra 和 RandK 各自运行 4 个随机种子。打开 `results/home/summary.csv`，先比较送达率 `delivery`，再看每条成功消息消耗的发送次数 `tx_per_del` 和延迟 `p95`。

用 `go build .` 编译独立程序，或用 `go test ./...` 运行测试。命令行帮助见 `go run . run -h`。

## 选择网络

| 配置 | 场景 | 可以观察什么 |
| --- | --- | --- |
| [home](configs/home.json) | 家庭局域网、移动设备、传感器和服务器 | 大包受 MTU 限制时，哪些路径仍可用 |
| [random](configs/random.json) | 随机生成多个局域网和移动节点 | 八种策略在同一批流量上的表现 |
| [outage](configs/outage.json) | 整个局域网间歇离线 | OSPF 的检测周期对恢复速度和控制开销的影响 |
| [extreme](configs/extreme.json) | 固定从传感器发往服务器，途中可走卫星或蜂窝链路 | 慢速链路上的超时、重试和 ACK 延迟 |

时间单位为秒，消息大小为字节。每次模拟先预热 5 秒，然后以平均每秒 `rate` 条的速率生成泊松流量。到 `T` 时停止生成新事件，继续模拟 `drain` 秒。每条消息从 `sizes` 中均匀抽取载荷大小，再加 24 字节包头。可用 `pair` 指定源和目的节点 ID，省略时随机选取两个不同节点。

### 比较策略

- `solo` 为每种策略创建独立网络，适合按相同种子和流量事件逐条比较。
- `each` 让所有策略在同一网络中各发一份，顺序随机，默认相隔 0.25 秒。策略数量会影响总负载。
- `random` 把每个事件随机分给一种策略，所有策略共享网络和带宽。
- `mixed` 按随机顺序轮流分配事件。每轮每个策略各得一条消息，整场模拟中分到的消息数最多相差一条。

```sh
go run . run configs/outage.json -mix random -start 20 -seeds 8 -j 4 -o results/shared
```

这条命令使用种子 20 到 27，最多并发运行 4 个模拟。没有指定 `-o` 时，输出目录为 `results/<配置名>_<模式>_go`。重复运行会覆盖同名 CSV。

## 编写转发算法

[mine.go](mine.go) 中的 RandK 每跳从候选出边中等概率、不放回地抽取最多 `k` 条。把下面的对象放到配置的 `algos` 数组里，即可同时运行三个不同的扇出值。

```json
{
  "name": "sample",
  "cls": "RandK",
  "args": {"ttl": 8, "r": 1, "to": 2},
  "grid": {"k": [1, 2, 3]}
}
```

1. 在同一个 Go 包中定义结构体，嵌入 `Base`，在 `init()` 中使用 `Register` 注册构造函数。`cls` 对应注册名，`name` 用于汇总结果，请为每个实例取不同的名字。
2. 在 `Forward(c, r)` 中读取 `c.Cands`，用 `c.Pick(link)` 选择出边。框架已检查链路在线估计、MTU 和缓冲区，并排除上一跳。未选边时丢包。
3. 按需实现 `Retry(n, ttl)`，返回本次 TTL、超时秒数和是否发送。`n = 0` 为首发。示例等待 2 秒仍未收到 ACK 时最多重试 1 次。`Base` 默认只发一次。

完整接口见 [algo.go](algo.go)。[baseline.go](baseline.go) 提供 Local、Static、Dijkstra、DijkstraK 和 Flood。Static 使用初始拓扑，Dijkstra 系列可读取实时全局状态。[ospf.go](ospf.go) 实现简化的单区域 OSPF 和快速预设，支持 ECMP。

## 批量测试

在根目录添加实现了 `Algo` 的 Go 文件，在 `init()` 里调用 `Register`。运行 [start.py](start.py) 时会重新编译程序，通过 `clsim list` 读取注册表。新增算子自动参加批测，不需要维护 Python 名单。单次 `clsim run` 仍然只运行配置文件里的实例。

使用 Python 3.10+。以下命令依次安装汇总依赖、预览计划、运行批测。

```sh
python -m pip install -r requirements.txt
python start.py --dry-run
python start.py --seeds 20 --chunk 5 -j 4 -o data/demo
```

默认选用 `home`，跑 `solo` 和 `mixed` 两种模式，每种设置使用 4 个种子。场景配置中的 `args`、`name` 和 `grid` 都会保留，已配置过的类不会额外生成默认实例。其余类使用构造函数默认值。若配置中的实例共享同一初始 TTL，自动加入的类也会沿用该 TTL。自定义参数的取值范围由你在 `grid` 里指定。每种参数组合都是独立的实例，在 `mixed` 中会一起竞争带宽。

| 目的 | 命令 |
| --- | --- |
| 单独测试指定的类 | `python start.py --algos Local RandK --modes solo -o data/subset` |
| 仅运行 JSON 列出的实例 | `python start.py --configured-only -o data/configured` |
| 扫描 TTL | `python start.py grid --ttls 2 4 8 --cases home random` |
| 按场景速率的倍数改变负载 | `python start.py load --loads 0.5 1 2 --cases outage` |
| 预览 TTL 和负载的全部组合 | `python start.py full --cases home random outage extreme --dry-run` |
| 运行 Go 自检和 Python 端到端测试 | `python start.py check` |

`grid` 默认扫描 TTL 1–12，`load` 默认使用 1、0.5、2、4 倍速率，`full` 取二者的笛卡尔积。要让不同实例按同一组 TTL 比较，使用 `--ttls` 并从 JSON 的 `grid` 中移除 `ttl`。使用 `--details 2` 可以额外保存种子编号小于 2 的逐条消息。默认时限取 8 秒和 `drain` 的较小值，也可用 `--deadline` 指定。

**中断后重跑同一条命令**，脚本会校验计划、程序和已完成分块的校验值，跳过已完成部分。可以修改 `-j`。修改代码、算子、配置、种子范围或分块大小后，请换一个输出目录。同一目录一次运行一个批测进程。

### 批测结果

以 `data/demo` 为例，先看 `solo/data/load_curves.csv` 和 `mixed/data/load_curves.csv`。对应目录中的 `all_metrics.csv.gz` 包含跨种子均值、标准差、95% t 置信区间半宽和合并计数指标。运行计划和原始数据位于 `<模式>/<场景>/L<序号>/` 下。每个 `part_*` 存放一批种子的压缩 CSV，`tables/` 存放该负载的汇总和延迟尾部分布。

- `paired.csv.gz` 将各实例与本计划的首个实例按相同 TTL 和种子配对，`delta_pp` 表示 A 减 B 的百分点差。在共享网络中配对的是种子，每个策略收到的消息可能不同。
- `heatmap.csv` 在多个 TTL 下统计首次达到目标的最小采样 TTL。只有该种子在全部采样点都有有效值才计入分母。
- `first_0`、`first_1` 和 `first_2` 分别统计首发和前两次重试首次送达的消息数。`first_3plus` 合并第三次及之后的重试。

只需采集数据时可用 `--skip-summary`，此时无需第三方 Python 包。安装依赖后可单独重算汇总，例如 `python summarize.py data/demo --reference Local --thresholds 0.8 0.95`。参数 `--reference` 使用实例名。

## 读取结果

| 文件 | 粒度 | 主要字段 |
| --- | --- | --- |
| `runs.csv` | 每个策略实例和种子一行 | 可达数 `n`、不可达数 `unreach`、送达率 `delivery`、确认率 `acked` |
| `summary.csv` | 每个策略实例一行 | 跨种子均值、送达延迟分位数、发送开销和控制流量 |
| `msgs.csv` | 每条消息一行，需开启 `-msgs` | 事件号、端点、送达与确认延迟、尝试次数、丢包原因 |

送达率与确认率只统计初始拓扑中存在可容纳该包的路径的消息。延迟分位数只使用成功送达的消息，汇总时先按种子计算，再取均值。`ctl_Bps` 是全网上报流量，在共享网络中只计一次。`proto_Bps` 是各路由协议自身的控制流量。

[world.go](world.go) 中的带宽、抖动和丢包参数用于模拟。链路按队列和事件建模，具体无线物理层和完整 OSPF 报文交换经过简化。

## 许可证

[MIT](LICENSE)
