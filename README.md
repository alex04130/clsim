# clsim

A discrete-event simulator for comparing packet forwarding strategies across wired, wireless and satellite links. Written in Go, with no external dependencies.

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
