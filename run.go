// 运行模拟。一个 seed 是一次模拟，四种模式（配置里的 mix，或命令行 -mix）：
//
//	each    混跑：一个网络里每个流量事件每种算法各发一条（相隔 gap 秒），算法之间会互相抢带宽
//	mixed   混跑：每一组事件按随机顺序轮流分给各算法
//	random  混跑：每个事件随机分给一种算法
//	solo    单跑：每种算法各占一个网络，世界和流量与混跑完全相同，只是互不干扰
//
// 同一个 seed 下四种模式的世界和流量事件都一样，可以按 (seed, ev) 配对。
package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const Warm = 5.0 // 开头留给上报包收敛的时间，这段不发消息

type AlgoCfg struct {
	Name string
	Cls  string
	Args map[string]any
	Grid map[string][]any
}

type Config struct {
	Topo struct {
		Name string
		Args map[string]any
	}
	T       float64
	Drain   *float64
	Rate    float64
	Sizes   []int
	Seeds   int
	Vary    float64
	Mix     string
	Gap     *float64
	BWScale float64 `json:"bw_scale"`
	Algos   []AlgoCfg
	Pair    []int // optional fixed [source, destination] node IDs
}

func (c *Config) drain() float64 {
	if c.Drain == nil {
		return 30
	}
	return *c.Drain
}
func (c *Config) end() float64 { return c.T + c.drain() }

func loadConfig(path string) *Config {
	b, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		panic(err)
	}
	if c.Mix == "" {
		c.Mix = "each"
	}
	return c
}

// loadAlgos：grid 里的列表做笛卡尔积，每个组合是一个算法实例。每次模拟都要新建一份（算法可能带状态）。
func loadAlgos(c *Config) []Algo {
	var out []Algo
	for _, a := range c.Algos {
		keys := make([]string, 0, len(a.Grid))
		for k := range a.Grid {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		idx := make([]int, len(keys))
		for {
			args, name := Args{}, a.Name
			for k, v := range a.Args {
				args[k] = v
			}
			for i, k := range keys {
				args[k] = a.Grid[k][idx[i]]
				name += fmt.Sprintf(",%s=%v", k, args[k])
			}
			x := makeAlgo(a.Cls, args)
			x.Info().Name = name
			out = append(out, x)
			i := len(keys) - 1
			for ; i >= 0; i-- {
				idx[i]++
				if idx[i] < len(a.Grid[keys[i]]) {
					break
				}
				idx[i] = 0
			}
			if i < 0 {
				break
			}
		}
	}
	return out
}

func kinds(c *Config) map[string]Kind {
	sc := c.BWScale
	if sc == 0 {
		sc = 1
	}
	m := map[string]Kind{}
	for k, v := range KINDS {
		v.BW *= sc
		m[k] = v
	}
	return m
}

type trafEv struct {
	t          float64
	a, b, size int
	algo, ev   int
}

// traffic：流量事件，只取决于 seed。泊松到达，收发节点均匀随机。
func traffic(c *Config, seed uint64, nNodes, nAlgos, only int) []trafEv {
	r := NewRng(seed, sTraf)
	assignment := NewRng(seed, sTraf, 1) // Changing the roster must not change the workload.
	if len(c.Pair) > 0 && (len(c.Pair) != 2 || c.Pair[0] < 0 || c.Pair[1] < 0 || c.Pair[0] >= nNodes || c.Pair[1] >= nNodes || c.Pair[0] == c.Pair[1]) {
		panic("pair must contain two distinct valid node IDs")
	}
	gap := 0.25
	if c.Gap != nil {
		gap = *c.Gap
	}
	var out []trafEv
	var block []int
	for now, ev := Warm, 0; ; ev++ {
		now += r.Exp(1 / c.Rate)
		if now >= c.T {
			break
		}
		a := r.Intn(nNodes)
		b := (a + 1 + r.Intn(nNodes-1)) % nNodes
		size := c.Sizes[r.Intn(len(c.Sizes))]
		if len(c.Pair) > 0 {
			a, b = c.Pair[0], c.Pair[1]
		}
		switch c.Mix {
		case "mixed":
			if ev%nAlgos == 0 {
				block = assignment.Perm(nAlgos)
			}
			out = append(out, trafEv{now, a, b, size, block[ev%nAlgos], ev})
		case "each": // 顺序随机、相隔 gap 秒，免得同一瞬间挤在同一条链路上排队
			order := assignment.Perm(nAlgos)
			for j, i := range order {
				out = append(out, trafEv{now + float64(j)*gap, a, b, size, i, ev})
			}
		case "random":
			pick := assignment.Intn(nAlgos)
			out = append(out, trafEv{now, a, b, size, pick, ev})
		default:
			out = append(out, trafEv{now, a, b, size, only, ev})
		}
	}
	return out
}

// build 建好网络并排好所有流量事件。only：solo 模式下这次模拟跑第几个算法，否则 -1。
func build(c *Config, seed uint64, algos []Algo, only int, log bool) *Net {
	net := NewNet(seed, kinds(c), c.Vary)
	net.LogOn, net.Algos = log, algos
	mk, ok := topos[c.Topo.Name]
	if !ok {
		panic("没有这个拓扑: " + c.Topo.Name)
	}
	mk(net, Args(c.Topo.Args))
	for i, a := range algos { // 带协议的算法（OSPF 之类）在这个网络里启动
		if only < 0 || i == only {
			net.Attach(a)
		}
	}
	for _, e := range traffic(c, seed, len(net.Nodes), len(algos), only) {
		e := e
		net.Sim.At(e.t, func() { net.Send(net.Nodes[e.a], net.Nodes[e.b], e.size, e.algo, e.ev) })
	}
	return net
}

func pct(d []float64, p float64) float64 { // 和 numpy.percentile 一样的线性插值
	if len(d) == 0 {
		return math.NaN()
	}
	x := p / 100 * float64(len(d)-1)
	i := int(x)
	if i+1 >= len(d) {
		return d[len(d)-1]
	}
	return d[i] + (x-float64(i))*(d[i+1]-d[i])
}

func round(x float64, n int) float64 {
	p := math.Pow(10, float64(n))
	return math.Round(x*p) / p
}

// stats：一组消息的指标；不可达的不计入。
func stats(all []*Msg) []KV {
	var ms []*Msg
	for _, m := range all {
		if m.Reach {
			ms = append(ms, m)
		}
	}
	var d []float64
	var hops, tx, dups, att, acked float64
	why := map[string]float64{}
	first := []int{0}
	var timely, timelyAck, gaveUp float64
	for _, m := range ms {
		if m.GaveUp {
			gaveUp++
		}
		if m.TDel >= 0 && !m.Late {
			timely++
		}
		if m.TAck >= 0 && !m.GaveUp {
			timelyAck++
		}
		for len(first) <= int(m.Att) {
			first = append(first, 0)
		}
		tx += float64(m.Tx)
		dups += float64(m.Dups)
		att += float64(m.Att + 1)
		if m.TAck >= 0 {
			acked++
		}
		if m.TDel >= 0 {
			first[m.AttDel]++
			d = append(d, m.TDel-m.T0)
			hops += float64(m.Hops)
		} else if m.Why == WNone {
			why["inflight"]++
		} else {
			why[whyName[m.Why]]++
		}
	}
	sort.Float64s(d)
	k, nd := math.Max(1, float64(len(ms))), math.Max(1, float64(len(d)))
	out := []KV{{"n", float64(len(ms))}, {"unreach", float64(len(all) - len(ms))}, {"delivery", round(float64(len(d))/k, 4)},
		{"acked", round(acked/k, 4)}, {"p50", round(pct(d, 50), 4)}, {"p95", round(pct(d, 95), 4)}, {"p99", round(pct(d, 99), 4)},
		{"hops", round(hops/nd, 2)}, {"tx_per_del", round(tx/nd, 2)}, // 每条送达消息的数据包发送次数
		{"dups", round(dups/k, 2)}, {"attempts", round(att/k, 2)}}
	out = append(out, KV{"delivered", float64(len(d))}, KV{"data_tx", tx},
		KV{"del_before_stop", timely / k}, KV{"ack_before_stop", timelyAck / k}, KV{"gave_up", gaveUp / k})
	if len(d) == 0 {
		for i := range out {
			if out[i].K == "tx_per_del" || out[i].K == "hops" {
				out[i].V = math.NaN()
			}
		}
	}
	for i, v := range first {
		out = append(out, KV{fmt.Sprintf("first_%d", i), float64(v)})
	}
	ws := make([]string, 0, len(why))
	for w := range why {
		ws = append(ws, w)
	}
	sort.Strings(ws)
	for _, w := range ws {
		out = append(out, KV{"f_" + w, round(why[w]/k, 4)})
	}
	return out
}

type job struct {
	seed uint64
	only int
}

type result struct {
	runs [][]KV
	msgs [][]string
	ev   uint64
}

func runOne(c *Config, j job, wantMsgs bool) result {
	algos := loadAlgos(c)
	net := build(c, j.seed, algos, j.only, false)
	dur := c.end()
	net.Run(dur)
	pstat := map[Algo][]KV{}
	for slot, p := range net.protos { // 协议的控制开销（和数据、上报包分开）以及它自己的统计
		var pk, by float64
		var kv []KV
		for i, sub := range p.Subs() {
			pk += net.PCtl[slot][i][0]
			by += net.PCtl[slot][i][1]
			kv = append(kv, KV{sub + "_Bps", round(net.PCtl[slot][i][1]/dur, 1)})
		}
		pstat[p] = append(append([]KV{{"proto_pps", round(pk/dur, 2)}, {"proto_Bps", round(by/dur, 1)}}, kv...), p.Finish(net)...)
	}
	var res result
	res.ev = net.Sim.N
	for i, a := range algos {
		if j.only >= 0 && i != j.only {
			continue
		}
		var ms []*Msg
		for _, m := range net.Msgs {
			if int(m.Algo) == i {
				ms = append(ms, m)
			}
		}
		row := []KV{{"algo", a.Info().Name}}
		row = append(row, a.Info().Tag...)
		row = append(row, KV{"seed", float64(j.seed)})
		row = append(row, stats(ms)...)
		row = append(row, KV{"ctl_Bps", round(net.Ctl[1]/dur, 1)})
		row = append(row, pstat[a]...)
		res.runs = append(res.runs, row)
	}
	if wantMsgs {
		f := func(x float64) string {
			if x < 0 {
				return ""
			}
			return fmt.Sprintf("%.6f", x)
		}
		for _, m := range net.Msgs {
			w := ""
			if m.Why != WNone {
				w = whyName[m.Why]
			}
			del, ack := "", ""
			if m.TDel >= 0 {
				del = f(m.TDel - m.T0)
			}
			if m.TAck >= 0 {
				ack = f(m.TAck - m.T0)
			}
			res.msgs = append(res.msgs, []string{algos[m.Algo].Info().Name, fmt.Sprint(j.seed), fmt.Sprint(m.Ev), fmt.Sprint(m.ID), m.Src.Name, m.Dst.Name,
				fmt.Sprint(m.Size), fmt.Sprint(b2i(m.Reach)), fmt.Sprint(b2i(m.TDel >= 0)), fmt.Sprint(b2i(m.TAck >= 0)), del, ack,
				fmt.Sprint(m.AttDel), fmt.Sprint(m.Att + 1), fmt.Sprint(m.Hops), fmt.Sprint(m.Tx), fmt.Sprint(m.Atx), fmt.Sprint(m.Dups), w})
		}
	}
	return res
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func cell(v any) string {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) {
			return ""
		}
		return fmt.Sprintf("%g", x)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func writeCSV(path string, rows [][]KV) {
	var keys []string
	seen := map[string]bool{}
	for _, r := range rows {
		for _, kv := range r {
			if !seen[kv.K] {
				seen[kv.K] = true
				keys = append(keys, kv.K)
			}
		}
	}
	f, err := os.Create(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.Write(keys)
	for _, r := range rows {
		m := map[string]any{}
		for _, kv := range r {
			m[kv.K] = kv.V
		}
		rec := make([]string, len(keys))
		for i, k := range keys {
			rec[i] = cell(m[k])
		}
		w.Write(rec)
	}
	w.Flush()
}

// report：按算法实例汇总各 seed 的均值 ± 95% CI，写 summary.csv 并打印三张表。
func report(runs [][]KV, out string) {
	var names, keys []string
	groups, seenK := map[string][][]KV{}, map[string]bool{}
	for _, r := range runs {
		name := r[0].V.(string)
		if groups[name] == nil {
			names = append(names, name)
		}
		groups[name] = append(groups[name], r)
		for _, kv := range r {
			if !seenK[kv.K] {
				seenK[kv.K] = true
				keys = append(keys, kv.K)
			}
		}
	}
	var summ [][]KV
	get := map[string]map[string]any{}
	for _, name := range names {
		rs := groups[name]
		row := []KV{{"algo", name}, {"seeds", float64(len(rs))}}
		for _, k := range keys {
			if k == "algo" || k == "seed" {
				continue
			}
			var vals []float64
			var other any
			numeric := true
			for _, r := range rs {
				found := false
				for _, kv := range r {
					if kv.K == k {
						found = true
						if x, ok := kv.V.(float64); ok {
							if !math.IsNaN(x) {
								vals = append(vals, x)
							}
						} else if kv.V != "" {
							numeric, other = false, kv.V
						}
					}
				}
				if !found {
					vals = append(vals, 0) // 这个 seed 没出现这种情况，算 0
				}
			}
			if !numeric {
				row = append(row, KV{k, other}) // 算法参数之类的非数值列
				continue
			}
			if len(vals) == 0 {
				row = append(row, KV{k, ""})
				continue
			}
			mean := 0.0
			for _, v := range vals {
				mean += v
			}
			mean /= float64(len(vals))
			row = append(row, KV{k, round(mean, 4)})
			if k == "delivery" || k == "p99" || k == "tx_per_del" {
				ci := 0.0
				if len(vals) > 1 {
					ss := 0.0
					for _, v := range vals {
						ss += (v - mean) * (v - mean)
					}
					ci = 1.96 * math.Sqrt(ss/float64(len(vals)-1)) / math.Sqrt(float64(len(vals)))
				}
				row = append(row, KV{k + "_ci", round(ci, 4)})
			}
		}
		summ = append(summ, row)
		get[name] = map[string]any{}
		for _, kv := range row {
			get[name][kv.K] = kv.V
		}
	}
	if out != "" {
		writeCSV(filepath.Join(out, "summary.csv"), summ)
	}
	table := func(cols []string, f func(any) string) {
		for _, c := range cols {
			fmt.Printf("%11s", strings.TrimPrefix(c, "f_"))
		}
		fmt.Println()
		for _, name := range names {
			fmt.Printf("%11s", name)
			for _, c := range cols[1:] {
				fmt.Printf("%11s", f(get[name][c]))
			}
			fmt.Println()
		}
	}
	table([]string{"algo", "n", "delivery", "acked", "p50", "p95", "p99", "hops", "tx_per_del", "dups", "attempts"}, cell)
	var why, ctl []string
	for _, k := range keys {
		if strings.HasPrefix(k, "f_") {
			why = append(why, k)
		}
		if strings.HasSuffix(k, "_Bps") || strings.HasPrefix(k, "conv_") || k == "proto_pps" {
			ctl = append(ctl, k)
		}
	}
	mx := func(k string) float64 {
		m := 0.0
		for _, name := range names {
			if x, ok := get[name][k].(float64); ok && x > m {
				m = x
			}
		}
		return m
	}
	sort.SliceStable(why, func(i, j int) bool { return mx(why[i]) > mx(why[j]) })
	fmt.Println("\n没送到的原因（占可达消息的比例）")
	table(append([]string{"algo"}, why...), func(v any) string {
		x, _ := v.(float64)
		return fmt.Sprintf("%.1f%%", 100*x)
	})
	if mx("proto_Bps") > 0 {
		fmt.Println("\n控制开销（B/s；ctl = 框架的上报包，全网一份；proto = 这个算法自己的协议包）和收敛")
		table(append([]string{"algo"}, ctl...), cell)
	}
}

func cmdRun(path string, j int, out, mix string, seeds int, wantMsgs bool, start int) {
	if start < 0 {
		panic("start must be non-negative")
	}
	c := loadConfig(path)
	if mix != "" {
		c.Mix = mix
	}
	if seeds > 0 {
		c.Seeds = seeds
	}
	if j < 1 || c.Seeds < 1 || len(c.Algos) == 0 || len(c.Sizes) == 0 || c.Rate <= 0 || c.T <= Warm || c.drain() < 0 || (c.Mix != "each" && c.Mix != "solo" && c.Mix != "random" && c.Mix != "mixed") {
		panic("check concurrency, seeds, algos, sizes, rate, T, drain and mix")
	}
	if out == "" {
		out = filepath.Join("results", strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))+"_"+c.Mix+"_go")
	}
	os.MkdirAll(out, 0o755)
	n := len(loadAlgos(c))
	var jobs []job
	for s := start; s < start+c.Seeds; s++ {
		if c.Mix == "solo" {
			for i := 0; i < n; i++ {
				jobs = append(jobs, job{uint64(s), i})
			}
		} else {
			jobs = append(jobs, job{uint64(s), -1})
		}
	}
	res := make([]result, len(jobs))
	t0 := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	done := 0
	sem := make(chan struct{}, j) // 一次模拟一个 goroutine；单次模拟内部是串行的
	for i := range jobs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			res[i] = runOne(c, jobs[i], wantMsgs)
			<-sem
			mu.Lock()
			done++
			fmt.Fprintf(os.Stderr, "\r%d/%d 次模拟, %.0f s", done, len(jobs), time.Since(t0).Seconds())
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	el := time.Since(t0).Seconds()
	var runs [][]KV
	var ev uint64
	for _, r := range res {
		runs = append(runs, r.runs...)
		ev += r.ev
	}
	fmt.Fprintf(os.Stderr, "\n%d 个事件, %.1f s, 每核 %.2f us/事件\n", ev, el, 1e6*el*math.Min(float64(j), float64(len(jobs)))/float64(ev))
	writeCSV(filepath.Join(out, "runs.csv"), runs)
	if wantMsgs {
		f, _ := os.Create(filepath.Join(out, "msgs.csv"))
		w := csv.NewWriter(f)
		w.Write([]string{"algo", "seed", "ev", "id", "src", "dst", "size", "reach", "delivered", "acked", "delay", "ack_delay", "att_del", "attempts", "hops", "tx", "atx", "dups", "why"})
		for _, r := range res {
			w.WriteAll(r.msgs)
		}
		w.Flush()
		f.Close()
	}
	report(runs, out)
	fmt.Printf("模式 %s -> %s\n", c.Mix, out)
}
