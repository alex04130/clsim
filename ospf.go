// OSPF 基线（单区域），可开 ECMP。对照用：现实中 TCP/IP 主流路由在这个网络上的表现。
//
// 节点只靠自己发的包了解网络：
//
//	Hello   每 Hello 秒在每条出边上发一次；Dead 秒没收到对端的 Hello 就判邻接断开
//	LSA     每个节点通告自己的邻接（邻居、代价、MTU），带序号；邻接一变就泛洪，另每 Refresh 秒刷新
//	LSAck   可靠泛洪：没被确认的 LSA 每 Rxmt 秒重发（Rxmt=0 关掉）
//	SPF     LSDB 变了以后等 SpfDelay 秒再重算，期间继续用旧路由
//
// 这些包和数据包一样排队、占带宽、会丢，开销单独统计。
//
// 和真实 OSPF 的差别：新邻接建立时直接把整个 LSDB 发给对方（代替 DBD/LSR 交换）；LSA 里带每条边的 MTU，
// 这样可以只在装得下这条消息的边上算路；比链路 MTU 大的 LSA 切成几片发，收齐才算；没有区域和汇总。
package main

import (
	"math"
	"sort"
)

const (
	oHello = iota
	oLSA
	oAck
)

func init() {
	mk := func(a Args, hello, dead, rxmt float64) Algo {
		return &OSPF{Base: a.Base(), Hello: a.F("hello_interval", hello), Dead: a.F("dead_interval", dead),
			Refresh: a.F("lsa_refresh", 1800), SpfDelay: a.F("spf_delay", 0.05), Rxmt: a.F("rxmt_interval", rxmt),
			Detect: a.S("detect", "hello"), CostMode: a.S("cost", "delay"), RefBW: a.F("ref_bw", 1e7),
			ECMP: a.B("ecmp", false), Tol: a.F("ecmp_tol", 0), Measure: a.B("measure", true), ObsDt: a.F("obs_dt", 0.5),
			R: a.I("r", 0), To: a.F("to", Inf)}
	}
	Register("OSPF", func(a Args) Algo { return mk(a, 10, 40, 5) })
	Register("OSPFFast", func(a Args) Algo { return mk(a, 1, 3, 1) }) // 快速预设
}

type lsaLink struct {
	nbr       int32
	lid, plid int32 // 出边 id、反向边 id
	cost      float64
	mtu       int32
}

type lsa struct {
	origin int32
	seq    int
	links  []lsaLink
	size   int
}

func sameLinks(a, b []lsaLink) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type lsaPart struct { // 包里的一项：一个完整的 LSA，或它的第 i/k 片
	x    *lsa
	i, k int
}

type ackEnt struct {
	origin int32
	seq    int
}

type adj struct { // 一条出边上的邻接
	rx, sent float64 // 上次收到、上次发出 Hello
	full     bool    // 双向
	pend     map[int32]*lsa
}

type oEdge struct {
	v   int32
	c   float64
	mtu int32
	lid int32
}

type fragKey struct {
	l      *Link
	origin int32
}

type frag struct {
	seq  int
	have map[int]bool
}

type rtKey struct {
	dst, size int32
}

type ost struct { // 一个节点的 OSPF 状态
	adj    map[*Link]*adj
	db     []*lsa // 按 origin 编号
	seq    int
	own    *lsa
	graph  [][]oEdge
	edges  []int32 // 路由图里的边 id
	have   []bool
	rt     map[rtKey][]int32
	sg     map[int32][][]halfEdge // 按 size 缓存的简单图
	spfDue bool
	frag   map[fragKey]*frag
}

type OSPF struct {
	Base
	Hello, Dead             float64
	Refresh, SpfDelay, Rxmt float64
	Detect                  string // "hello"：只靠 Hello 超时；"bearer"：再加承载层通知（有检测延迟，像开了 BFD）
	CostMode                string // "delay"：链路标称延迟；"bw"：max(1, 参考带宽 / 链路带宽 取整)
	RefBW                   float64
	ECMP                    bool // 代价在最优值 (1+Tol) 倍以内的下一跳都算等价，按 (src, dst) 哈希选一条
	Tol                     float64
	Measure                 bool // 统计收敛情况（旁观者，不影响协议）
	ObsDt                   float64
	R                       int // 源端重发（默认不重发，和其他基线一致）
	To                      float64

	net  *Net
	slot int
	st   []*ost
	nspf int64
	obs  struct {
		ok, n     int
		badSince  float64
		eps       []float64
		ver, nspf int64
		last      bool
	}
}

func (s *OSPF) Subs() []string { return []string{"hello", "lsa", "lsack"} }

func (s *OSPF) Retry(n, ttl int) (int, float64, bool) { return ttl, s.To, n <= s.R }

// ---------- 启动 ----------

func (s *OSPF) Attach(net *Net, slot int) {
	s.net, s.slot = net, slot
	s.st = make([]*ost, len(net.Nodes))
	s.obs.badSince, s.obs.ver, s.obs.last = -1, -1, true
	sim := &net.Sim
	for _, n := range net.Nodes {
		n := n
		s.st[n.ID] = &ost{adj: map[*Link]*adj{}, db: make([]*lsa, len(net.Nodes)), rt: map[rtKey][]int32{}, frag: map[fragKey]*frag{}}
		r := NewRng(net.Seed, 104729, uint64(n.ID), uint64(slot))
		sim.At(r.Uniform(0, s.Hello), func() { s.hello(n) })
		sim.At(r.Uniform(0, s.Refresh), func() { s.refresh(n) })
		if s.Rxmt > 0 {
			sim.At(r.Uniform(0, s.Rxmt), func() { s.rxmt(n) })
		}
	}
	if s.Measure {
		sim.At(s.ObsDt, s.observe)
	}
}

func (s *OSPF) adj(n *Node, l *Link) *adj {
	st := s.st[n.ID]
	a := st.adj[l]
	if a == nil {
		a = &adj{rx: math.Inf(-1), sent: math.Inf(-1), pend: map[int32]*lsa{}}
		st.adj[l] = a
	}
	return a
}

func (s *OSPF) cost(l *Link) float64 {
	k := s.net.Kinds[l.Kind]
	if s.CostMode == "delay" {
		return k.Delay
	}
	return math.Max(1, math.Floor(s.RefBW/k.BW))
}

// ---------- Hello 和邻接 ----------

func (s *OSPF) usable(n *Node, l *Link) bool { return s.Detect == "hello" || l.Est.Up }

func (s *OSPF) hello(n *Node) {
	s.net.Sim.At(s.net.Sim.T+s.Hello, func() { s.hello(n) })
	if n.On {
		for _, l := range n.Out {
			if s.usable(n, l) {
				s.say(n, l)
			}
		}
	}
}

func (s *OSPF) say(n *Node, l *Link) {
	a, now := s.adj(n, l), s.net.Sim.T
	a.sent = now
	s.net.SendCtl(s.slot, l, oHello, now-a.rx < s.Dead, HDR+20) // 内容：我最近有没有听到你
}

func (s *OSPF) down(n *Node, l *Link) { // 邻接断开
	a := s.adj(n, l)
	a.rx, a.pend = math.Inf(-1), map[int32]*lsa{}
	if a.full {
		a.full = false
		s.originate(n, false)
	}
}

func (s *OSPF) OnNote(n *Node, l *Link) { // 承载层通知（Detect="bearer" 才用）
	if s.Detect == "bearer" && n.On {
		if l.Est.Up {
			s.say(n, l)
		} else {
			s.down(n, l)
		}
	}
}

func (s *OSPF) OnPower(n *Node, on bool) { // 关机：邻接全丢；开机：通告自己（暂时没有邻居），马上打招呼
	for _, a := range s.st[n.ID].adj {
		a.rx, a.full, a.pend = math.Inf(-1), false, map[int32]*lsa{}
	}
	if on {
		s.originate(n, false)
		for _, l := range n.Out {
			if s.usable(n, l) {
				s.say(n, l)
			}
		}
	}
}

// ---------- 收包 ----------

func (s *OSPF) OnCtl(n *Node, p *Packet, lin *Link) {
	l := lin.Peer // n 回对端的那条出边
	a, now, st := s.adj(n, l), s.net.Sim.T, s.st[n.ID]
	switch p.Sub {
	case oHello:
		a.rx = now
		s.net.Sim.At(now+s.Dead, func() { // Dead 秒到期：这期间没再收到 Hello 就断
			if a.rx == now {
				s.down(n, l)
			}
		})
		was := a.full
		a.full = p.Body.(bool) // 对端也听得到我：双向
		if a.full != was {
			a.pend = map[int32]*lsa{}
			s.originate(n, false)
			if a.full { // 新邻接：把整个 LSDB 同步给对方
				var all []*lsa
				for _, x := range st.db {
					if x != nil && x.origin != n.ID {
						all = append(all, x)
					}
				}
				s.flood(n, all, l, -1)
			}
		}
		if (a.full != was || !a.full) && now-a.sent >= 1.0 { // 握手阶段立刻回一个，不等下一个周期
			s.say(n, l)
		}
	case oAck:
		for _, e := range p.Body.([]ackEnt) {
			if x := a.pend[e.origin]; x != nil && x.seq <= e.seq {
				delete(a.pend, e.origin)
			}
		}
	case oLSA:
		var acks []ackEnt
		for _, it := range p.Body.([]lsaPart) {
			x := it.x
			if it.k > 1 { // 分片：收齐才算
				fk := fragKey{l, x.origin}
				f := st.frag[fk]
				if f == nil || f.seq != x.seq {
					f = &frag{x.seq, map[int]bool{}}
					st.frag[fk] = f
				}
				f.have[it.i] = true
				if len(f.have) < it.k {
					continue
				}
				delete(st.frag, fk)
			}
			acks = append(acks, ackEnt{x.origin, x.seq})
			cur := st.db[x.origin]
			if y := a.pend[x.origin]; y != nil && y.seq <= x.seq { // 对方已经有了：算确认
				delete(a.pend, x.origin)
			}
			if cur == nil || x.seq > cur.seq { // 更新的：装进 LSDB，继续泛洪给其他邻居
				st.db[x.origin] = x
				if cur == nil || !sameLinks(cur.links, x.links) {
					s.changed(n)
				}
				s.flood(n, []*lsa{x}, nil, lin.A.ID)
			} else if x.seq < cur.seq { // 对方的更旧：把新的发回去
				s.flood(n, []*lsa{cur}, l, -1)
			}
		}
		if s.Rxmt > 0 {
			mx := (int(l.K.MTU) - HDR - 8) / 8
			if mx < 1 {
				mx = 1
			}
			for i := 0; i < len(acks); i += mx {
				j := i + mx
				if j > len(acks) {
					j = len(acks)
				}
				s.net.SendCtl(s.slot, l, oAck, acks[i:j], HDR+8+8*(j-i))
			}
		}
	}
}

// ---------- LSA ----------

func (s *OSPF) originate(n *Node, force bool) {
	st := s.st[n.ID]
	var links []lsaLink
	for _, l := range n.Out {
		if a := st.adj[l]; a != nil && a.full {
			links = append(links, lsaLink{l.B.ID, l.ID, l.Peer.ID, s.cost(l), l.K.MTU})
		}
	}
	if !force && st.own != nil && sameLinks(st.own.links, links) {
		return
	}
	st.seq++
	st.own = &lsa{n.ID, st.seq, links, 20 + 16*len(links)}
	st.db[n.ID] = st.own
	s.changed(n)
	s.flood(n, []*lsa{st.own}, nil, -1)
}

func (s *OSPF) refresh(n *Node) {
	s.net.Sim.At(s.net.Sim.T+s.Refresh, func() { s.refresh(n) })
	if n.On {
		s.originate(n, true)
	}
}

// flood：发给所有双向邻接（only 非空时只发这一条；skip>=0 时跳过这个邻居）。
func (s *OSPF) flood(n *Node, xs []*lsa, only *Link, skip int32) {
	if len(xs) == 0 {
		return
	}
	st := s.st[n.ID]
	for _, l := range n.Out {
		if only != nil && l != only {
			continue
		}
		a := st.adj[l]
		if a == nil || !a.full || l.B.ID == skip {
			continue
		}
		if s.Rxmt > 0 {
			for _, x := range xs {
				a.pend[x.origin] = x
			}
		}
		s.send(l, xs)
	}
}

// send：打包进不超过 MTU 的包里；单个 LSA 太大就切片。
func (s *OSPF) send(l *Link, xs []*lsa) {
	mx := int(l.K.MTU) - HDR - 8
	var items []lsaPart
	size := 0
	for _, x := range xs {
		if x.size > mx {
			k := (x.size + mx - 1) / mx
			for i := 0; i < k; i++ {
				sz := x.size - i*mx
				if sz > mx {
					sz = mx
				}
				s.net.SendCtl(s.slot, l, oLSA, []lsaPart{{x, i, k}}, HDR+8+sz)
			}
			continue
		}
		if size+x.size > mx {
			s.net.SendCtl(s.slot, l, oLSA, items, HDR+8+size)
			items, size = nil, 0
		}
		items = append(items, lsaPart{x, 0, 1})
		size += x.size
	}
	if len(items) > 0 {
		s.net.SendCtl(s.slot, l, oLSA, items, HDR+8+size)
	}
}

func (s *OSPF) rxmt(n *Node) { // 重发还没被确认的 LSA
	s.net.Sim.At(s.net.Sim.T+s.Rxmt, func() { s.rxmt(n) })
	if !n.On {
		return
	}
	st := s.st[n.ID]
	for _, l := range n.Out {
		if a := st.adj[l]; a != nil && a.full && len(a.pend) > 0 {
			xs := make([]*lsa, 0, len(a.pend))
			for _, x := range a.pend {
				xs = append(xs, x)
			}
			sort.Slice(xs, func(i, j int) bool { return xs[i].origin < xs[j].origin })
			s.send(l, xs)
		}
	}
}

// ---------- SPF ----------

func (s *OSPF) changed(n *Node) {
	st := s.st[n.ID]
	if !st.spfDue {
		st.spfDue = true
		s.net.Sim.At(s.net.Sim.T+s.SpfDelay, func() { s.spf(n) })
	}
}

func (s *OSPF) spf(n *Node) { // 给 LSDB 拍个快照当路由图；只认两端都通告了的边
	st := s.st[n.ID]
	nl := len(s.net.Links)
	if len(st.have) < nl {
		st.have = make([]bool, nl+64)
	}
	have := st.have // 按链路 id：这条边有没有被它的发送端通告
	for i := range have {
		have[i] = false
	}
	for _, x := range st.db {
		if x != nil {
			for _, e := range x.links {
				have[e.lid] = true
			}
		}
	}
	g := make([][]oEdge, len(st.db))
	edges := st.edges[:0]
	for _, x := range st.db {
		if x != nil {
			for _, e := range x.links {
				if have[e.plid] {
					g[x.origin] = append(g[x.origin], oEdge{e.nbr, e.cost, e.mtu, e.lid})
					edges = append(edges, e.lid)
				}
			}
		}
	}
	st.graph, st.edges, st.rt, st.sg, st.spfDue = g, edges, map[rtKey][]int32{}, map[int32][][]halfEdge{}, false
	s.nspf++
}

// route：n 去 dst 的下一跳出边 id（装得下 size 字节的边上算）。不开 ECMP 时最多一条。
func (s *OSPF) route(n *Node, dst, size int32) []int32 {
	st := s.st[n.ID]
	k := rtKey{dst, size}
	if r, ok := st.rt[k]; ok {
		return r
	}
	sg, ok := st.sg[size]
	if !ok {
		N := len(st.db)
		w := make([]float64, N*N) // 和全知 Dijkstra 一样：每对节点只留最便宜的一条边，当无向图算
		for i := range w {
			w[i] = Inf
		}
		for u, es := range st.graph {
			for _, e := range es {
				if size <= e.mtu && e.c < w[u*N+int(e.v)] {
					w[u*N+int(e.v)], w[int(e.v)*N+u] = e.c, e.c
				}
			}
		}
		sg = make([][]halfEdge, N)
		for a := 0; a < N; a++ {
			for b := 0; b < N; b++ {
				if w[a*N+b] < Inf {
					sg[a] = append(sg[a], halfEdge{int32(b), w[a*N+b]})
				}
			}
		}
		if st.sg == nil {
			st.sg = map[int32][][]halfEdge{}
		}
		st.sg[size] = sg
	}
	dist, nh := spf(sg, dst)
	var r []int32
	if nh[n.ID] >= 0 && st.graph != nil {
		mine := append([]oEdge(nil), st.graph[n.ID]...)
		sort.Slice(mine, func(i, j int) bool {
			return mine[i].c < mine[j].c || (mine[i].c == mine[j].c && mine[i].lid < mine[j].lid)
		})
		if s.ECMP {
			lim := dist[n.ID] * (1 + s.Tol) * (1 + 1e-9)
			for _, e := range mine {
				if size <= e.mtu && dist[e.v] < dist[n.ID] && e.c+dist[e.v] <= lim {
					r = append(r, e.lid)
				}
			}
			sort.Slice(r, func(i, j int) bool { return r[i] < r[j] })
		} else {
			for _, e := range mine {
				if size <= e.mtu && e.v == nh[n.ID] {
					r = []int32{e.lid}
					break
				}
			}
		}
	}
	st.rt[k] = r
	return r
}

// ---------- 转发 ----------

func (s *OSPF) Forward(c *Ctx, _ *Rng) {
	n, p := c.Node, c.P
	r := s.route(n, p.Dst, p.Size)
	if len(r) == 0 { // 路由表里没有：此刻真有通路的算黑洞，否则是真的不可达
		c.Why = WNopath
		if c.Net.Hop(n, c.Dst(), p.Size, true) != nil {
			c.Why = WBlackhole
		}
		return
	}
	i := 0
	if len(r) > 1 {
		h := NewRng(c.Net.Seed, uint64(p.Src), uint64(p.Dst), uint64(n.ID))
		i = h.Intn(len(r))
	}
	c.Pick(c.Net.Links[r[i]])
}

// ---------- 收敛统计（旁观者：读真实拓扑和各节点的路由图，不影响协议）----------

func (s *OSPF) observe() {
	net, o := s.net, &s.obs
	now := net.Sim.T
	net.Sim.At(now+s.ObsDt, s.observe)
	if o.ver != net.Ver || o.nspf != s.nspf { // 拓扑或路由图变过才重新比
		o.ver, o.nspf = net.Ver, s.nspf
		N := len(net.Nodes)
		comp := make([]int32, N) // 真实拓扑的连通分量
		for i := range comp {
			comp[i] = int32(i)
		}
		var find func(x int32) int32
		find = func(x int32) int32 {
			for comp[x] != x {
				comp[x] = comp[comp[x]]
				x = comp[x]
			}
			return x
		}
		cnt := make([]int, N) // 每个分量里真实在线的边数
		for _, l := range net.Links {
			if l.Up {
				comp[find(l.A.ID)] = find(l.B.ID)
			}
		}
		for _, l := range net.Links {
			if l.Up {
				cnt[find(l.A.ID)]++
			}
		}
		o.last = true
		for _, n := range net.Nodes {
			if !n.On {
				continue
			}
			c, k := find(n.ID), 0
			for _, lid := range s.st[n.ID].edges { // 节点路由图里、落在自己分量内的边，必须正好是真实在线的那些
				l := net.Links[lid]
				if find(l.A.ID) == c {
					if !l.Up {
						k = -1
						break
					}
					k++
				}
			}
			if k != cnt[c] {
				o.last = false
				break
			}
		}
	}
	o.n++
	if o.last {
		o.ok++
		if o.badSince >= 0 {
			o.eps = append(o.eps, now-o.badSince)
			o.badSince = -1
		}
	} else if o.badSince < 0 {
		o.badSince = now
	}
}

func (s *OSPF) Finish(net *Net) []KV {
	if !s.Measure {
		return nil
	}
	o := &s.obs
	e := append([]float64(nil), o.eps...)
	sort.Float64s(e)
	out := []KV{{"conv_frac", float64(o.ok) / math.Max(1, float64(o.n))}, {"conv_n", float64(len(e))}}
	if len(e) > 0 {
		out = append(out, KV{"conv_p50", e[len(e)/2]}, KV{"conv_p95", e[int(float64(len(e))*.95)]})
	} else {
		out = append(out, KV{"conv_p50", ""}, KV{"conv_p95", ""})
	}
	return out
}
