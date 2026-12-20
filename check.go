// 框架自检：clsim check。
package main

import (
	"fmt"
	"math"
	"reflect"
)

func must(ok bool, format string, a ...any) {
	if !ok {
		panic("自检失败: " + fmt.Sprintf(format, a...))
	}
}

func baseCfg() *Config {
	c := &Config{T: 120, Rate: 5, Sizes: []int{64, 1024, 16384}, Vary: 0.2, Mix: "each"}
	c.Topo.Name = "home"
	return c
}

func mk(cls string, a Args) Algo {
	x := makeAlgo(cls, a)
	x.Info().Name = cls
	return x
}

func goRun(c *Config, a Algo, seed uint64, log, trace bool) *Net {
	net := build(c, seed, []Algo{a}, -1, log)
	net.Trace = trace
	net.Run(c.end())
	return net
}

type mrow struct {
	tdel, tack    float64
	tx, atx, dups int32
	att           int16
}

func rows(n *Net) []mrow {
	var r []mrow
	for _, m := range n.Msgs {
		r = append(r, mrow{m.TDel, m.TAck, m.Tx, m.Atx, m.Dups, m.Att})
	}
	return r
}

type mkey struct {
	src, dst, size int32
	t0             float64
}

func traf(n *Net) map[int32]mkey {
	r := map[int32]mkey{}
	for _, m := range n.Msgs {
		r[m.Ev] = mkey{m.Src.ID, m.Dst.ID, m.Size, 0}
	}
	return r
}

func delivery(n *Net) float64 {
	var ok, all float64
	for _, m := range n.Msgs {
		if m.Reach {
			all++
			if m.TDel >= 0 {
				ok++
			}
		}
	}
	return ok / all
}

func quietKinds() map[string]Kind { // 没有丢包、没有抖动、没有通断
	q := map[string]Kind{}
	for k, v := range KINDS {
		v.Loss, v.Jitter, v.UpMean, v.DownMean = 0, 0, 0, 0
		q[k] = v
	}
	return q
}

func check() {
	// 1 手算时延：两点一条 eth，无丢包无抖动，1000 B 消息
	q := quietKinds()
	net := NewNet(0, q, 0)
	net.Algos = []Algo{mk("Local", Args{})}
	a, b := net.Node("PC", "a"), net.Node("PC", "b")
	net.Duplex(a, b, "eth")
	net.Sim.At(10, func() { net.Send(a, b, 1000, 0, 0) })
	net.Run(20)
	m := net.Msgs[0]
	d := float64(HDR+1000)*8/q["eth"].BW + .001
	k := float64(HDR)*8/q["eth"].BW + .001
	must(math.Abs(m.TDel-10-d) < 1e-12 && math.Abs(m.TAck-10-d-k) < 1e-12, "时延 %v %v", m.TDel, m.TAck)
	must(m.Tx == 1 && m.Atx == 1 && m.Dups == 0 && m.Hops == 1, "计数")
	fmt.Printf("1 手算时延 ok: 数据 %.3f us, ack 往返 %.3f us\n", d*1e6, (d+k)*1e6)

	// 2 确定性：同 seed 同算法重跑，逐条一致
	c := baseCfg()
	must(reflect.DeepEqual(rows(goRun(c, mk("Local", Args{}), 1, false, false)), rows(goRun(c, mk("Local", Args{}), 1, false, false))), "Local 不确定")
	fl := func() Algo { return mk("Flood", Args{"ttl": 6.0}) }
	must(reflect.DeepEqual(rows(goRun(c, fl(), 1, false, false)), rows(goRun(c, fl(), 1, false, false))), "Flood 不确定")
	fmt.Println("2 确定性 ok")

	// 3 公共随机数：同 seed 不同算法，链路通断序列和消息序列完全一样
	n1, n2, n3 := goRun(c, mk("Local", Args{}), 1, true, false), goRun(c, mk("Dijkstra", Args{}), 1, true, false), goRun(c, fl(), 1, true, false)
	must(reflect.DeepEqual(n1.Log, n2.Log) && reflect.DeepEqual(n1.Log, n3.Log) && len(n1.Log) > 50, "世界不一致 %d", len(n1.Log))
	must(reflect.DeepEqual(traf(n1), traf(n3)), "消息序列不一致")
	fmt.Printf("3 同 seed 同世界 ok: %d 次链路通断, %d 条消息\n", len(n1.Log), len(n1.Msgs))

	// 4 NAT：inet 网段里的边必须有一端是公网
	cr := baseCfg()
	cr.Topo.Name = "random"
	for _, n := range []*Net{n1, goRun(cr, mk("Local", Args{}), 1, false, false)} {
		g := n.Segs["inet"]
		must(len(g.pairs) > 0, "inet 没有边")
		for _, ls := range g.pairs {
			must(ls[0].A.Class == "Server" || ls[0].B.Class == "Server", "两个 NAT 节点之间有边")
		}
	}
	fmt.Println("4 NAT 规则 ok")

	// 5 无故障网络：没有丢包、没有通断、没有移动，三个基线都应全部送达
	old := KINDS
	KINDS = quietKinds()
	cs := baseCfg()
	cs.Topo.Name, cs.Topo.Args, cs.Sizes, cs.Vary = "random", map[string]any{"phones": 0.0, "p_iot": 0.0}, []int{64, 1024}, 0
	for _, cls := range []string{"Local", "Static", "Dijkstra"} {
		n := goRun(cs, mk(cls, Args{}), 1, false, false)
		for _, m := range n.Msgs {
			must(m.Reach && m.TAck >= 0, "%s 有消息没送到", cls)
		}
	}
	KINDS = old
	fmt.Println("5 无故障全送达 ok")

	// 5b 全知基线要看 MTU：16 kB 的消息不会被送上 BLE/LoRa/卫星/UART
	for _, cls := range []string{"Static", "Dijkstra"} {
		n := goRun(c, mk(cls, Args{}), 1, false, false)
		for _, x := range n.Drops {
			must(x[DATA][WMtu] == 0, "%s 有 mtu 丢包", cls)
		}
	}
	fmt.Println("5b 基线遵守 MTU ok")

	// 5c/5d 混跑：一个网络里三种算法各发一份；三种模式的流量事件完全相同
	c3 := baseCfg()
	c3.Algos = []AlgoCfg{{Name: "local", Cls: "Local"}, {Name: "static", Cls: "Static"}, {Name: "dijkstra", Cls: "Dijkstra"}}
	run3 := func(mix string, only int) *Net {
		cc := *c3
		cc.Mix = mix
		n := build(&cc, 1, loadAlgos(&cc), only, false)
		n.Run(cc.end())
		return n
	}
	ne, ns, nr := run3("each", -1), run3("solo", 2), run3("random", -1)
	must(len(ne.Msgs) == 3*len(traf(ne)), "混跑消息数")
	must(reflect.DeepEqual(traf(ne), traf(ns)) && reflect.DeepEqual(traf(ne), traf(nr)), "三种模式流量不一致")
	for _, m := range ns.Msgs {
		must(m.Algo == 2, "solo 里混进了别的算法")
	}
	fmt.Printf("5c 混跑 ok: %d 条消息；5d 三种模式流量一致 ok\n", len(ne.Msgs))

	// 6 多副本：带宽充足时泛洪的投递率和全知单路径相当（带宽紧张时泛洪会自己把网络堵死，那是正常现象）
	big := baseCfg()
	big.BWScale = 100
	nf, nd := goRun(big, mk("Flood", Args{"ttl": 8.0}), 1, false, false), goRun(big, mk("Dijkstra", Args{}), 1, false, false)
	dups := int32(0)
	for _, m := range nf.Msgs {
		dups += m.Dups
	}
	// Dijkstra 读的是真实拓扑，泛洪只知道本端已经发现的链路，所以允许差两个点以内
	must(delivery(nf) >= delivery(nd)-0.02 && delivery(nd) >= 0.5 && dups > 0, "泛洪 %.3f dijkstra %.3f", delivery(nf), delivery(nd))
	fmt.Printf("6 带宽充足: 泛洪 %.3f, dijkstra %.3f；基准带宽: 泛洪 %.3f, dijkstra %.3f\n", delivery(nf), delivery(nd),
		delivery(goRun(c, mk("Flood", Args{"ttl": 8.0}), 1, false, false)), delivery(n2))

	// 7 重启：最多 r+1 次 attempt；收到 ack 后不再重启
	nr2 := goRun(big, mk("Flood", Args{"ttl": 8.0, "r": 3.0, "to": 2.0}), 1, false, false)
	for _, m := range nr2.Msgs {
		must(m.Att <= 3, "attempt 超了")
		must(!(m.TAck >= 0 && m.TAck-m.T0 < 2 && m.Att != 0), "已经 ack 还在重启")
	}
	must(delivery(nr2) >= delivery(nf), "重启反而更差")
	fmt.Printf("7 重启 ok: 投递率 %.3f → %.3f\n", delivery(nf), delivery(nr2))

	// 9 静态网络（没有通断、没有丢包）：收敛后 OSPF 每条消息走的路和全知 Dijkstra 完全相同
	KINDS = quietKinds()
	st := baseCfg()
	st.Topo.Name, st.Topo.Args, st.Vary, st.T, st.Rate = "random", map[string]any{"phones": 0.0, "p_iot": 0.0}, 0, 80, 20
	paths := func(a Algo) (map[int32][]int32, *Net) {
		n := goRun(st, a, 1, false, true)
		p := map[int32][]int32{}
		for _, m := range n.Msgs {
			if m.T0 > 30 {
				p[m.Ev] = m.Path
				must(m.TDel >= 0, "静态网络上有消息没送到")
			}
		}
		return p, n
	}
	ref, _ := paths(mk("Dijkstra", Args{}))
	for _, a := range []Algo{mk("OSPF", Args{}), mk("OSPFFast", Args{}), mk("OSPF", Args{"detect": "bearer"})} {
		got, _ := paths(a)
		must(reflect.DeepEqual(got, ref) && len(ref) > 500, "OSPF 和 Dijkstra 选路不同")
	}
	KINDS = old
	fmt.Printf("9 静态网络上 OSPF 和 Dijkstra 选路相同 ok: %d 条消息\n", len(ref))

	// 10 断一条边：a-b-d 便宜，a-c-d 贵；t=100 断开 a-b，看 a→d 的消息多久后改走 c
	cut := func(al Algo) float64 {
		n := NewNet(3, quietKinds(), 0)
		n.Algos = []Algo{al}
		a, b, c, d := n.Node("PC", "a"), n.Node("PC", "b"), n.Node("PC", "c"), n.Node("PC", "d")
		ab := n.Duplex(a, b, "wifi")
		n.Duplex(b, d, "wifi")
		n.Duplex(a, c, "inet")
		n.Duplex(c, d, "inet")
		n.Attach(al)
		n.Trace = true
		for i := 0; i < 480; i++ {
			n.Sim.At(60+float64(i)*0.25, func() { n.Send(a, d, 64, 0, 0) })
		}
		n.Sim.At(100, func() { ab[0].Flip(false) })
		n.Run(200)
		sw := Inf
		for _, m := range n.Msgs {
			if m.T0 < 100 {
				must(reflect.DeepEqual(m.Path, []int32{a.ID, b.ID, d.ID}), "断边前没走 b")
			}
			if len(m.Path) > 1 && m.Path[1] == c.ID && m.T0 < sw {
				sw = m.T0
			}
		}
		for _, m := range n.Msgs {
			if m.T0 >= sw {
				must(reflect.DeepEqual(m.Path, []int32{a.ID, c.ID, d.ID}), "切换后没走 c")
			} else if m.TDel < 0 {
				must(m.Why == WDown || m.Why == WCut, "期间的消息应当发到了断掉的边上")
			}
		}
		return sw - 100
	}
	dh, df, db := cut(mk("OSPF", Args{})), cut(mk("OSPFFast", Args{})), cut(mk("OSPF", Args{"detect": "bearer"}))
	must(dh >= 29 && dh <= 41, "hello 模式 %.2f", dh)
	must(df >= 1.5 && df <= 3.5, "快速预设 %.2f", df)
	must(db >= 1.0 && db <= 1.5, "bearer 模式 %.2f", db) // wifi 的承载层检测延迟是 1 秒
	fmt.Printf("10 断边后绕开: 只靠 Hello %.1f s（dead 40 s）, 快速预设 %.1f s（dead 3 s）, 承载层通知 %.2f s（检测延迟 1 s）\n", dh, df, db)

	// 11 ECMP：两条等价路。同一对 (src, dst) 始终走同一条；不同节点对大致各占一半；不开 ECMP 时全走同一条
	ecmp := func(al Algo) float64 {
		n := NewNet(5, quietKinds(), 0)
		n.Algos = []Algo{al}
		a, z, b, c := n.Node("PC", "a"), n.Node("PC", "z"), n.Node("PC", "b"), n.Node("PC", "c")
		var S, T []*Node
		for i := 0; i < 8; i++ {
			S = append(S, n.Node("PC", fmt.Sprintf("s%d", i)))
			T = append(T, n.Node("PC", fmt.Sprintf("t%d", i)))
		}
		n.Duplex(a, b, "wifi")
		n.Duplex(a, c, "wifi")
		n.Duplex(b, z, "wifi")
		n.Duplex(c, z, "wifi")
		for i := range S {
			n.Duplex(S[i], a, "eth")
			n.Duplex(T[i], z, "eth")
		}
		n.Attach(al)
		n.Trace = true
		for k := 0; k < 4; k++ {
			for i := range S {
				for j := range T {
					x, y := S[i], T[j]
					n.Sim.At(20+float64(k)*5+float64(i*8+j)*0.05, func() { n.Send(x, y, 64, 0, 0) })
				}
			}
		}
		n.Run(60)
		mid := map[[2]int32]map[int32]bool{}
		for _, m := range n.Msgs {
			must(m.TDel >= 0 && len(m.Path) == 5, "ECMP 测试里有消息没送到")
			k := [2]int32{m.Src.ID, m.Dst.ID}
			if mid[k] == nil {
				mid[k] = map[int32]bool{}
			}
			mid[k][m.Path[2]] = true
		}
		viaB := 0.0
		for _, v := range mid {
			must(len(v) == 1, "同一对节点走了两条路")
			if v[b.ID] {
				viaB++
			}
		}
		return viaB / float64(len(mid))
	}
	fb := ecmp(mk("OSPFFast", Args{"ecmp": true}))
	must(fb >= 0.3 && fb <= 0.7, "ECMP 分布 %.2f", fb)
	f0 := ecmp(mk("OSPFFast", Args{}))
	must(f0 == 0 || f0 == 1, "不开 ECMP 却分流了")
	fmt.Printf("11 ECMP ok: 64 个节点对里 %.0f%% 走 b，其余走 c；同一对始终同一条路\n", 100*fb)

	// 12 OSPF 也是确定的；同 seed 下世界和消息序列与其他算法相同
	o1, o2 := goRun(c, mk("OSPF", Args{}), 1, true, false), goRun(c, mk("OSPF", Args{}), 1, true, false)
	must(reflect.DeepEqual(rows(o1), rows(o2)) && reflect.DeepEqual(o1.Log, n1.Log) && reflect.DeepEqual(traf(o1), traf(n1)), "OSPF 不确定或改了世界")
	fmt.Println("12 OSPF 确定性、同世界 ok")
	fmt.Println("全部通过")
}
