// 离散事件网络模拟器核心：Sim / Packet / Link / Seg / Node / Net。
// 只建模以下四种包：data、ack、rep（上报）、ctl（算法自己的协议包）。链路内部实现不建模。
package main

import (
	"math"
	"sort"
)

const (
	HDR    = 24   // 包头字节
	RepT   = 1.0  // 上报周期 s
	DVInf  = 60.0 // 距离向量上限 s，超过视为不可达
	Alpha  = 0.2  // 延迟估计的 EWMA 系数
	AlphaL = 0.05 // 丢包率估计的 EWMA 系数
)

var Inf = math.Inf(1)

// 互相独立的随机流
const (
	sWorld = iota
	sLoss
	sTraf
	sFwd
	sTopo
)

// 包类型
const (
	DATA = iota
	ACK
	REP
	CTL
	nKind
)

var kindName = [nKind]string{"data", "ack", "rep", "ctl"}

// 丢包原因
const (
	WDown = iota
	WMtu
	WQueue
	WMem
	WLoss
	WCut
	WRxfull
	WTTL
	WStuck
	WSrcoff
	WNoroute
	WLoop
	WNopath
	WBlackhole
	nWhy
	WNone = 255
)

var whyName = [nWhy]string{"down", "mtu", "queue", "mem", "loss", "cut", "rxfull", "ttl", "stuck", "srcoff", "noroute", "loop", "nopath", "blackhole"}

// ---------------- 事件堆 ----------------

type event struct {
	t  float64
	l  *Link // 非空：包 p 到达链路 l 的对端
	p  Packet
	ep int32
	f  func() // 其他事件
}

// 堆里只放 (时刻, 序号, 事件下标)，不含指针：交换便宜，也不触发 GC 写屏障。事件本体放在 ev 里，用完回收。
type hent struct {
	t   float64
	seq uint64
	i   int32
}

type Sim struct {
	T    float64
	q    []hent
	ev   []event
	free []int32
	seq  uint64
	N    uint64 // 处理过的事件数
}

func (s *Sim) push(e event) {
	var i int32
	if k := len(s.free); k > 0 {
		i = s.free[k-1]
		s.free = s.free[:k-1]
		s.ev[i] = e
	} else {
		i = int32(len(s.ev))
		s.ev = append(s.ev, e)
	}
	s.q = append(s.q, hent{e.t, s.seq, i})
	s.seq++
	a := s.q
	for k := len(a) - 1; k > 0; {
		p := (k - 1) / 2
		if a[p].t < a[k].t || (a[p].t == a[k].t && a[p].seq < a[k].seq) {
			break
		}
		a[k], a[p] = a[p], a[k]
		k = p
	}
}

// At 在时刻 t 执行 f。
func (s *Sim) At(t float64, f func()) { s.push(event{t: t, f: f}) }

func (s *Sim) Run(until float64) {
	for len(s.q) > 0 && s.q[0].t <= until {
		a := s.q
		h := a[0]
		n := len(a) - 1
		a[0] = a[n]
		a = a[:n]
		for i := 0; ; {
			l, r, m := 2*i+1, 2*i+2, i
			if l < n && (a[l].t < a[m].t || (a[l].t == a[m].t && a[l].seq < a[m].seq)) {
				m = l
			}
			if r < n && (a[r].t < a[m].t || (a[r].t == a[m].t && a[r].seq < a[m].seq)) {
				m = r
			}
			if m == i {
				break
			}
			a[i], a[m] = a[m], a[i]
			i = m
		}
		s.q = a
		e := s.ev[h.i]
		s.ev[h.i] = event{}
		s.free = append(s.free, h.i)
		s.T = h.t
		s.N++
		if e.l != nil {
			e.l.arrive(&e.p, e.ep)
		} else {
			e.f()
		}
	}
	s.T = until
}

// ---------------- 开关过程 ----------------

// onoff：开 ~Exp(UpMean)，关 ~Pareto(α=1.2，均值 DownMean)。UpMean<=0 时永远开。
type onoff struct {
	UpMean, DownMean float64
	st               int8 // 0 还没开始，1 开，2 关
}

func (o *onoff) next(now float64, r *Rng, flip func(bool)) (float64, bool) {
	if o.UpMean <= 0 {
		return 0, false
	}
	first := o.st == 0
	if first || o.st == 2 {
		o.st = 1
	} else {
		o.st = 2
	}
	if !first {
		flip(o.st == 1)
	}
	if o.st == 1 {
		return now + r.Exp(o.UpMean), true
	}
	return now + o.DownMean/6*(1+r.Pareto(1.2)), true
}

type updater interface {
	update(now float64) (float64, bool)
}

// ---------------- 包、消息 ----------------

type Packet struct {
	Kind, Sub     uint8 // Sub：ctl 包的子类型
	Proto         int16 // ctl 包属于哪个协议
	Att, TTL, Hop int16 // TTL：还能再转发几跳
	Mid, Size     int32
	Src, Dst      int32 // 节点编号
	Prev          int32 // 上一跳节点编号，-1 表示没有
	Seq           int32
	TS            float64
	Body          any // rep / ctl 的内容
}

// Est：节点对自己一条出边的认知。Up 来自承载层（有检测延迟），Loss/Delay 来自对端的上报包。
// Loss 是包级丢包率：逐跳重传之后还丢的比例，所以带重传的链路接近 0。
type Est struct {
	Up              bool
	Loss, Delay     float64
	Born, tDn, Down float64
	Fail            float64 // 本端直接看到的逐跳失败率（只有带确认的承载会反馈）
}

func (e *Est) Cost() float64 {
	p := math.Max(e.Loss, e.Fail)
	if !e.Up || p >= 0.999 {
		return Inf
	}
	return e.Delay / (1 - p)
}

// Avail：这条边建立以来，本端看到它在线的时间占比。
func (e *Est) Avail(now float64) float64 {
	if now <= e.Born {
		return 1
	}
	d := e.Down
	if e.tDn >= 0 {
		d += now - e.tDn
	}
	return 1 - d/(now-e.Born)
}

// Cand：一条候选出边和节点对它的估计。
type Cand struct {
	L     *Link
	Nbr   *Node
	Loss  float64 // 包级丢包率
	Delay float64 // 单向时延 s（含排队和重传）
	Cost  float64 // 经这条边到 dst 的估计总代价 s；不知道时是 +Inf
	Avail float64 // 在线时间占比
	Fail  float64 // 本端看到的逐跳失败率：重传用尽、对端内存满（nack）
	Queue float64 // 发送缓冲区占用比例 0..1
}

// Ctx：一次转发决策的上下文。
type Ctx struct {
	Net   *Net
	Node  *Node
	P     *Packet
	M     *Msg
	Now   float64
	Cands []Cand // 已过滤：认为在线、MTU 够、缓冲区放得下、不回上一跳
	Why   uint8  // 一条边都不选时的原因，默认 WStuck
	picks []*Link
}

// Pick 选一条边发一份。
func (c *Ctx) Pick(l *Link) { c.picks = append(c.picks, l) }
func (c *Ctx) Dst() *Node   { return c.M.Dst }

type Msg struct {
	ID         int32
	Src, Dst   *Node
	Size       int32
	T0         float64
	Reach      bool // t=0 的拓扑里 src 能否到 dst；false 的不计入统计
	Algo       int16
	Ev         int32 // 流量事件编号：同一个 ev 的消息只是算法不同
	Att, TTL   int16
	TDel, TAck float64 // 第一份副本到达 dst / 源端收到 ack 的时刻；-1 表示没有
	AttDel     int16
	Hops       int16
	Tx, Atx    int32 // 数据包、ack 的链路发送次数（含逐跳重传）
	Dups       int32
	GaveUp     bool
	Late       bool      // first data delivery occurred after the final source timeout
	Why        uint8     // 最后一次丢数据包的原因
	seen       [][]int32 // [attempt][节点]：0 没见过，否则是上一跳编号 + 2
	Path       []int32   // net.Trace 时记录走过的节点
}

// ---------------- 链路 ----------------

type Kind struct {
	MTU                     int32
	BW, Delay, Jitter, Loss float64
	ARQ                     int     // 逐跳重传次数（承载层自带的重传）
	Detect                  float64 // 承载层发现通断的延迟 s
	Buf                     float64 // 发送缓冲区字节数，满了尾丢
	UpMean, DownMean        float64 // 这条链路自己的通断周期 s，0 表示一直通
}

// Link：有向链路 a→b，黑盒：包进去，过一段时间出来或丢失。
type Link struct {
	net       *Net
	ID        int32
	A, B      *Node
	Kind      string
	K         Kind // 真实参数
	Nom, NomD float64
	onoff
	ok, alive bool // ok：自身通断；alive：网段成员关系还在
	Up        bool
	busy      float64
	epoch     int32
	Used      float64
	Peer      *Link
	Seg       *Seg
	wr, lr    Rng
	Est       Est // 发送端 A 对这条边的认知
	seq       int32
	repNext   float64
	rxLast    int32 // 接收端 B 的统计
	rxInit    bool
	rxLoss    float64
	rxDelay   float64
}

func (l *Link) update(now float64) (float64, bool) {
	return l.next(now, &l.wr, l.Flip)
}

// Flip 让一对链路一起通/断。
func (l *Link) Flip(on bool) {
	l.ok = on
	l.refresh()
	if l.Peer != nil {
		l.Peer.ok = on
		l.Peer.refresh()
	}
}

func (l *Link) refresh() {
	up := l.ok && l.alive && l.A.On && l.B.On && (l.Seg == nil || l.Seg.Up)
	if up == l.Up {
		return
	}
	n := l.net
	if d := l.busy - n.Sim.T; d > 0 {
		l.Used -= d // 队列里没发完的作废
	}
	l.Up, l.busy = up, 0
	l.epoch++
	n.Ver++
	if n.LogOn {
		n.Log = append(n.Log, LogEnt{n.Sim.T, l.ID, up})
	}
	n.Sim.At(n.Sim.T+l.K.Detect, func() { l.A.note(l) }) // 承载层过 Detect 秒后通知本端
}

// Backlog：发送缓冲区里还没发完的字节。
func (l *Link) Backlog(now float64) float64 {
	if b := l.busy - now; b > 0 {
		return b * l.K.BW / 8
	}
	return 0
}

// lost：包没到对端。带确认的承载（ARQ>0）会让本端知道这一跳失败了。
func (l *Link) lost(p *Packet, why uint8) {
	l.net.drop(p, why)
	if l.K.ARQ > 0 {
		l.A.fb(l, false)
	}
}

func (l *Link) Send(p *Packet) {
	n := l.net
	now := n.Sim.T
	size := float64(p.Size)
	if p.Size > l.K.MTU {
		n.drop(p, WMtu)
		return
	}
	if l.Backlog(now)+size > l.K.Buf { // 这条边的发送缓冲区满
		n.drop(p, WQueue)
		return
	}
	if l.A.held(now)+size > l.A.Mem { // 发送节点自己的内存满
		n.drop(p, WMem)
		return
	}
	if !l.Up {
		l.lost(p, WDown)
		return
	}
	tx := size * 8 / l.K.BW
	tries := 1 // 第 tries 次才发成功
	if l.K.Loss > 0 {
		tries = 1 + int(math.Log(l.lr.Float())/math.Log(l.K.Loss))
	}
	ok := tries <= l.K.ARQ+1
	if !ok {
		tries = l.K.ARQ + 1
	}
	dur := float64(tries)*tx + float64(tries-1)*2*l.K.Delay // 停等重传
	l.busy = math.Max(now, l.busy) + dur
	l.Used += dur
	l.A.hold(l.busy, size) // 发完之前一直占着节点内存
	n.count(p, tries)
	if !ok {
		l.lost(p, WLoss)
		return
	}
	n.Sim.push(event{t: l.busy + l.K.Delay + l.lr.Exp(l.K.Jitter), l: l, p: *p, ep: l.epoch})
}

func (l *Link) arrive(p *Packet, epoch int32) {
	if epoch != l.epoch { // 途中链路断过
		l.lost(p, WCut)
		return
	}
	b := l.B
	if p.Kind == DATA && b.ID != p.Dst && b.held(l.net.Sim.T)+float64(p.Size) > b.Mem {
		l.lost(p, WRxfull) // 接收节点内存满：带确认的承载立刻 nack
		return
	}
	if l.K.ARQ > 0 {
		l.A.fb(l, true)
	}
	b.recv(p, l)
}

// ---------------- 网段 ----------------

// Seg：成员两两直连。Nat 为 true 时两个成员至少一个是公网才建边。内部怎么走不建模。
type Seg struct {
	net  *Net
	Name string
	Kind string
	Nat  bool
	Up   bool
	onoff
	mem   map[*Node]bool
	order []*Node
	links map[[2]int32][2]*Link
	pairs [][2]*Link
	wr    Rng
}

func (g *Seg) update(now float64) (float64, bool) {
	return g.next(now, &g.wr, func(on bool) {
		g.Up = on
		for _, ls := range g.pairs {
			ls[0].refresh()
			ls[1].refresh()
		}
	})
}

// ---------------- 节点 ----------------

type Place struct {
	Seg    string
	Public bool
}

type holdEnt struct {
	t, size float64
}

type Node struct {
	net      *Net
	ID       int32
	Name     string
	Class    string
	On       bool
	Multihop bool    // true：存邻居发来的距离向量；false：只知道邻居
	Mem      float64 // 节点内存字节数：所有出边缓冲区里的包加起来不能超过它
	Out, In  []*Link
	onoff
	Places [][]Place // 非空：在几个地点之间移动；空地点 = 完全离线
	Dwell  []float64
	at     int
	wr     Rng
	phase  float64
	nbrDV  [][]float64 // 按邻居编号：它最近一次通告的距离向量
	hq     []holdEnt
	hb     float64
	dvBest []float64
	dvVia  []int32
}

func (n *Node) update(now float64) (float64, bool) {
	if len(n.Places) == 0 {
		return n.next(now, &n.wr, n.Flip)
	}
	k := len(n.Places)
	if n.at >= 0 && k == 1 {
		return 0, false
	}
	i := 0
	if n.at >= 0 {
		i = (n.at + 1 + n.wr.Intn(k-1)) % k
		for _, p := range n.Places[n.at] {
			n.net.Leave(n, n.net.Segs[p.Seg])
		}
	}
	for _, p := range n.Places[i] {
		n.net.Join(n, n.net.Segs[p.Seg], p.Public)
	}
	n.at = i
	return now + n.wr.Exp(n.Dwell[i]), true
}

// Flip：节点开/关。关掉时所有链路都断。
func (n *Node) Flip(on bool) {
	n.On = on
	for _, l := range n.Out {
		l.refresh()
	}
	for _, l := range n.In {
		l.refresh()
	}
	for _, p := range n.net.protos {
		p.OnPower(n, on)
	}
}

// held：节点现在攒着多少字节没发出去。
func (n *Node) held(now float64) float64 {
	h := n.hq
	for len(h) > 0 && h[0].t <= now {
		n.hb -= h[0].size
		k := len(h) - 1
		h[0] = h[k]
		h = h[:k]
		for i := 0; ; {
			l, r, m := 2*i+1, 2*i+2, i
			if l < k && h[l].t < h[m].t {
				m = l
			}
			if r < k && h[r].t < h[m].t {
				m = r
			}
			if m == i {
				break
			}
			h[i], h[m] = h[m], h[i]
			i = m
		}
	}
	n.hq = h
	return n.hb
}

func (n *Node) hold(until, size float64) {
	n.hq = append(n.hq, holdEnt{until, size})
	h := n.hq
	for i := len(h) - 1; i > 0; {
		p := (i - 1) / 2
		if h[p].t <= h[i].t {
			break
		}
		h[i], h[p] = h[p], h[i]
		i = p
	}
	n.hb += size
}

// fb：承载层反馈，这条出边上一跳成功/失败。
func (n *Node) fb(l *Link, ok bool) {
	x := 0.0
	if !ok {
		x = 1
	}
	l.Est.Fail += AlphaL * (x - l.Est.Fail)
}

// note：承载层通知，这条出边通了/断了。
func (n *Node) note(l *Link) {
	e, now := &l.Est, n.net.Sim.T
	if e.Up && !l.Up {
		e.tDn = now
	} else if l.Up && !e.Up && e.tDn >= 0 {
		e.Down += now - e.tDn
		e.tDn = -1
	}
	e.Up = l.Up
	for _, p := range n.net.protos {
		p.OnNote(n, l)
	}
}

// via：邻居 nbr 到 dst 的已知代价；不知道时返回 +Inf。
func (n *Node) via(nbr, dst *Node) float64 {
	if nbr == dst {
		return 0
	}
	if !n.Multihop || n.nbrDV[nbr.ID] == nil {
		return Inf
	}
	return n.nbrDV[nbr.ID][dst.ID]
}

func (n *Node) cands(p *Packet, dst *Node, out []Cand) []Cand {
	now := n.net.Sim.T
	for _, l := range n.Out {
		e := &l.Est
		q := l.Backlog(now)
		if e.Up && p.Size <= l.K.MTU && q+float64(p.Size) <= l.K.Buf && l.B.ID != p.Prev {
			out = append(out, Cand{l, l.B, e.Loss, e.Delay, e.Cost() + n.via(l.B, dst), e.Avail(now), e.Fail, q / l.K.Buf})
		}
	}
	return out
}

func (n *Node) recv(p *Packet, l *Link) {
	if !n.On {
		return
	}
	switch p.Kind {
	case DATA:
		n.onData(p)
	case ACK:
		n.onAck(p)
	case REP:
		n.onRep(p, l)
	case CTL:
		n.net.protos[p.Proto].OnCtl(n, p, l)
	}
}

func (n *Node) onData(p *Packet) {
	net := n.net
	now := net.Sim.T
	m := net.Msgs[p.Mid]
	for int(p.Att) >= len(m.seen) {
		m.seen = append(m.seen, nil)
	}
	if m.seen[p.Att] == nil {
		m.seen[p.Att] = make([]int32, len(net.Nodes))
	}
	if m.seen[p.Att][n.ID] != 0 { // 这个 attempt 已经到过这个节点
		m.Dups++
		m.Why = WLoop
		return
	}
	m.seen[p.Att][n.ID] = p.Prev + 2
	if net.Trace {
		m.Path = append(m.Path, n.ID)
	}
	if n == m.Dst {
		if m.TDel < 0 {
			m.Late = m.GaveUp
			m.TDel, m.AttDel, m.Hops = now, p.Att, p.Hop
		}
		a := Packet{Kind: ACK, Mid: p.Mid, Att: p.Att, Src: n.ID, Dst: p.Src, Size: HDR, Prev: -1}
		n.onAck(&a)
		return
	}
	if p.TTL <= 0 {
		net.drop(p, WTTL)
		return
	}
	c := &net.ctx
	*c = Ctx{Net: net, Node: n, P: p, M: m, Now: now, Cands: n.cands(p, m.Dst, c.Cands[:0]), Why: WStuck, picks: c.picks[:0]}
	a := net.Algos[m.Algo]
	if a.Info().Global {
		a.Forward(c, &net.frng)
	} else {
		r := NewRng(net.Seed, sFwd, uint64(p.Mid), uint64(p.Att), uint64(n.ID))
		a.Forward(c, &r)
	}
	if len(c.picks) == 0 {
		net.drop(p, c.Why) // 没有可用出边，或算法一条都没选
		return
	}
	q := *p
	q.TTL, q.Hop, q.Prev = p.TTL-1, p.Hop+1, n.ID
	picks := append(net.sendBuf[:0], c.picks...)
	net.sendBuf = picks
	for _, l := range picks {
		l.Send(&q)
	}
}

// onAck：沿数据包来的路逐跳回去。
func (n *Node) onAck(p *Packet) {
	net := n.net
	m := net.Msgs[p.Mid]
	if n.ID == p.Dst {
		if m.TAck < 0 {
			m.TAck = net.Sim.T
		}
		return
	}
	nxt := int32(-1)
	if int(p.Att) < len(m.seen) && m.seen[p.Att] != nil {
		nxt = m.seen[p.Att][n.ID] - 2
	}
	var best *Link
	bc := Inf
	for _, l := range n.Out {
		if l.B.ID == nxt && l.Est.Up && p.Size <= l.K.MTU {
			if c := l.Est.Cost(); best == nil || c < bc {
				best, bc = l, c
			}
		}
	}
	if best == nil {
		net.drop(p, WNoroute)
		return
	}
	q := *p
	q.Hop, q.Prev = p.Hop+1, n.ID
	best.Send(&q)
}

// ---- 上报包：链路估计 + 距离向量 ----

type echoEnt struct {
	lid         int32
	loss, delay float64
}

type dvEnt struct {
	dst int32
	c   float64
}

type repMsg struct {
	t    float64
	echo []echoEnt
	dv   []dvEnt
}

// dv：到每个目的地的最小代价和下一跳邻居编号（-1 表示不知道）。
func (n *Node) dv() ([]float64, []int32) {
	N := len(n.net.Nodes)
	if len(n.dvBest) != N {
		n.dvBest, n.dvVia = make([]float64, N), make([]int32, N)
	}
	best, via := n.dvBest, n.dvVia
	for i := range best {
		best[i], via[i] = DVInf, -1
	}
	for _, l := range n.Out {
		c := l.Est.Cost()
		if math.IsInf(c, 1) {
			continue
		}
		b := l.B.ID
		if b != n.ID && c < best[b] {
			best[b], via[b] = c, b
		}
		if v := n.nbrDV[b]; v != nil {
			for t, x := range v {
				if int32(t) != n.ID && c+x < best[t] {
					best[t], via[t] = c+x, b
				}
			}
		}
	}
	return best, via
}

func (n *Node) tick() {
	net := n.net
	now := net.Sim.T
	net.Sim.At(now+RepT, n.tick)
	if !n.On {
		return
	}
	var best []float64
	var via []int32
	if n.Multihop {
		best, via = n.dv()
	}
	for _, l := range n.Out {
		if !l.Est.Up || now < l.repNext {
			continue
		}
		r := &repMsg{t: now}
		if n.Multihop {
			r.dv = make([]dvEnt, 0, len(via))
		}
		for _, x := range n.In { // 告诉对端：你到我的边质量如何
			if x.A == l.B && x.rxInit {
				r.echo = append(r.echo, echoEnt{x.ID, x.rxLoss, x.rxDelay})
			}
		}
		for t, v := range via { // 水平分割
			if v >= 0 && v != l.B.ID {
				r.dv = append(r.dv, dvEnt{int32(t), best[t]})
			}
		}
		if k := (int(l.K.MTU) - 16 - 8*len(r.echo)) / 6; len(r.dv) > k {
			sort.Slice(r.dv, func(i, j int) bool {
				return r.dv[i].c < r.dv[j].c || (r.dv[i].c == r.dv[j].c && r.dv[i].dst < r.dv[j].dst)
			})
			if k < 0 {
				k = 0
			}
			r.dv = r.dv[:k]
		}
		l.seq++
		p := Packet{Kind: REP, Mid: -1, Src: n.ID, Prev: -1, Seq: l.seq, Size: int32(16 + 8*len(r.echo) + 6*len(r.dv)), Body: r}
		l.repNext = now + math.Max(RepT, 20*float64(p.Size)*8/l.K.BW) - 1e-9 // 慢链路上控制流量不超过 5%
		l.Send(&p)
	}
}

func (n *Node) onRep(p *Packet, l *Link) {
	r := p.Body.(*repMsg)
	now := n.net.Sim.T
	if !l.rxInit {
		l.rxInit, l.rxLast, l.rxLoss, l.rxDelay = true, p.Seq-1, l.Nom, now-r.t
	}
	miss := int(p.Seq - l.rxLast - 1) // 序号缺口 = 丢掉的上报包
	if miss > 50 {
		miss = 50
	}
	for i := 0; i < miss; i++ {
		l.rxLoss += AlphaL * (1 - l.rxLoss)
	}
	l.rxLast, l.rxLoss = p.Seq, l.rxLoss*(1-AlphaL)
	l.rxDelay += Alpha * (now - r.t - l.rxDelay)
	for _, e := range r.echo {
		x := &n.net.Links[e.lid].Est
		x.Loss, x.Delay = e.loss, e.delay
	}
	if n.Multihop {
		v := n.nbrDV[p.Src]
		if v == nil {
			v = make([]float64, len(n.net.Nodes))
			n.nbrDV[p.Src] = v
		}
		for i := range v {
			v[i] = Inf
		}
		for _, e := range r.dv {
			v[e.dst] = e.c
		}
	}
}

// ---------------- 网络 ----------------

type LogEnt struct {
	T  float64
	ID int32
	Up bool
}

type Net struct {
	Seed    uint64
	Kinds   map[string]Kind
	Vary    float64
	Quiet   bool // 不发上报包，只跑世界
	Sim     Sim
	Nodes   []*Node
	Links   []*Link
	Segs    map[string]*Seg
	Msgs    []*Msg
	Algos   []Algo
	Ver     int64
	LogOn   bool
	Log     []LogEnt             // 每次链路通断
	Trace   bool                 // 每条消息记录路径
	Drops   [][nKind][nWhy]int64 // [算法序号；最后一格给上报包和协议包]
	Ctl     [2]float64           // 上报包 [次数, 字节]
	PCtl    [][][2]float64       // [协议][子类型] [次数, 字节]
	PStat   map[string]map[string]float64
	protos  []Proto
	frng    Rng
	trng    Rng
	t0      []bool
	snapped bool
	ctx     Ctx
	sendBuf []*Link
	orc     oracle
}

func NewNet(seed uint64, kinds map[string]Kind, vary float64) *Net {
	return &Net{Seed: seed, Kinds: kinds, Vary: vary, Segs: map[string]*Seg{}, PStat: map[string]map[string]float64{},
		frng: NewRng(seed, sFwd), trng: NewRng(seed, sTopo)}
}

func (n *Net) sched(o updater) {
	if t, ok := o.update(n.Sim.T); ok {
		n.Sim.At(t, func() { n.sched(o) })
	}
}

func (n *Net) Node(class, name string) *Node {
	x := &Node{net: n, ID: int32(len(n.Nodes)), Name: name, Class: class, On: true, Multihop: true, Mem: 16 << 20, at: -1}
	x.wr = NewRng(n.Seed, sWorld, 0, uint64(x.ID))
	n.Nodes = append(n.Nodes, x)
	for _, y := range n.Nodes {
		for len(y.nbrDV) < len(n.Nodes) {
			y.nbrDV = append(y.nbrDV, nil)
		}
	}
	n.Sim.At(n.Sim.T, func() { n.sched(x) })
	x.phase = x.wr.Uniform(0, RepT) // 第一次上报的时刻
	if !n.Quiet {
		n.Sim.At(n.Sim.T+x.phase, x.tick)
	}
	return x
}

func (n *Net) Seg(name, kind string, nat bool, upMean, downMean float64) *Seg {
	g := &Seg{net: n, Name: name, Kind: kind, Nat: nat, Up: true, mem: map[*Node]bool{}, links: map[[2]int32][2]*Link{}}
	g.UpMean, g.DownMean = upMean, downMean // 网段整体断网
	g.wr = NewRng(n.Seed, sWorld, 2, uint64(len(n.Segs)))
	n.Segs[name] = g
	n.Sim.At(n.Sim.T, func() { n.sched(g) })
	return g
}

func (n *Net) link(a, b *Node, kind string, like *Link, seg *Seg) *Link {
	k, ok := n.Kinds[kind]
	if !ok {
		panic("unknown link kind " + kind)
	}
	nom := k
	if like != nil { // 一对链路的两个方向用同一组真实参数
		k.Delay, k.Loss = like.K.Delay, like.K.Loss
	} else if n.Vary > 0 { // 真实参数在标称值附近抖动；节点一开始只知道标称值
		k.Delay *= math.Exp(n.trng.Normal() * n.Vary)
		k.Loss = math.Min(0.9, k.Loss*math.Exp(n.trng.Normal()*n.Vary))
	}
	l := &Link{net: n, ID: int32(len(n.Links)), A: a, B: b, Kind: kind, K: k, ok: true, alive: true, Seg: seg}
	l.UpMean, l.DownMean = k.UpMean, k.DownMean
	l.wr, l.lr = NewRng(n.Seed, sWorld, 1, uint64(l.ID)), NewRng(n.Seed, sLoss, uint64(l.ID))
	n.Links = append(n.Links, l)
	a.Out = append(a.Out, l)
	b.In = append(b.In, l)
	l.refresh()
	l.Nom = math.Pow(nom.Loss, float64(nom.ARQ+1)) // 标称的包级丢包率，估计值从这里起步
	l.NomD = nom.Delay
	l.Est = Est{Up: l.Up && n.Sim.T == 0, Loss: l.Nom, Delay: nom.Delay, Born: n.Sim.T, tDn: -1}
	n.Sim.At(n.Sim.T, func() { n.sched(l) })
	return l
}

// Duplex 建一对方向相反的链路，一起通断。
func (n *Net) Duplex(a, b *Node, kind string) [2]*Link { return n.duplex(a, b, kind, nil) }

func (n *Net) duplex(a, b *Node, kind string, seg *Seg) [2]*Link {
	x := n.link(a, b, kind, nil, seg)
	y := n.link(b, a, kind, x, seg)
	x.Peer, y.Peer = y, x
	y.UpMean = 0 // 由 x 驱动
	return [2]*Link{x, y}
}

func (n *Net) Join(x *Node, g *Seg, public bool) {
	for _, m := range g.order {
		if _, in := g.mem[m]; !in || (g.Nat && !(g.mem[m] || public)) {
			continue
		}
		k := [2]int32{x.ID, m.ID}
		if k[0] > k[1] {
			k[0], k[1] = k[1], k[0]
		}
		ls, ok := g.links[k]
		if !ok {
			ls = n.duplex(x, m, g.Kind, g)
			g.links[k] = ls
			g.pairs = append(g.pairs, ls)
		}
		for _, l := range ls {
			l.alive = true
			l.refresh()
		}
	}
	if _, in := g.mem[x]; !in {
		seen := false
		for _, m := range g.order {
			seen = seen || m == x
		}
		if !seen {
			g.order = append(g.order, x)
		}
	}
	g.mem[x] = public
}

func (n *Net) Leave(x *Node, g *Seg) {
	if _, in := g.mem[x]; !in {
		return
	}
	delete(g.mem, x)
	for _, ls := range g.pairs {
		if ls[0].A == x || ls[0].B == x {
			for _, l := range ls {
				l.alive = false
				l.refresh()
			}
		}
	}
}

// Attach：带协议的算法在这个网络里启动自己的定时器和状态。
func (n *Net) Attach(a Algo) {
	if p, ok := a.(Proto); ok {
		for _, q := range n.protos {
			if q == p {
				return
			}
		}
		n.protos = append(n.protos, p)
		n.PCtl = append(n.PCtl, make([][2]float64, len(p.Subs())))
		p.Attach(n, len(n.protos)-1)
	}
}

// SendCtl 在一条边上发一个协议包；和数据包一样排队、占带宽、会丢。
func (n *Net) SendCtl(slot int, l *Link, sub uint8, body any, size int) {
	p := Packet{Kind: CTL, Sub: sub, Proto: int16(slot), Mid: -1, Src: l.A.ID, Prev: -1, Size: int32(size), Body: body}
	l.Send(&p)
}

// ---- 消息和重启 ----

// Send 发一条消息：算法序号 algo，流量事件编号 ev。
func (n *Net) Send(src, dst *Node, size int, algo, ev int) *Msg {
	m := &Msg{ID: int32(len(n.Msgs)), Src: src, Dst: dst, Size: int32(size), T0: n.Sim.T, Reach: n.Reach(src, dst, size),
		Algo: int16(algo), Ev: int32(ev), Att: -1, TDel: -1, TAck: -1, AttDel: -1, Hops: -1, Why: WNone}
	n.Msgs = append(n.Msgs, m)
	n.attempt(m)
	return m
}

func (n *Net) attempt(m *Msg) {
	if m.TAck >= 0 {
		return
	}
	a := n.Algos[m.Algo]
	prev := int(m.TTL)
	if m.Att < 0 {
		prev = a.Info().TTL
	}
	ttl, timeout, ok := a.Retry(int(m.Att)+1, prev)
	if !ok {
		m.GaveUp = true
		return
	}
	m.Att++
	m.TTL = int16(ttl)
	p := Packet{Kind: DATA, Mid: m.ID, Att: m.Att, Src: m.Src.ID, Dst: m.Dst.ID, TTL: m.TTL, Size: HDR + m.Size, Prev: -1}
	if !m.Src.On {
		n.drop(&p, WSrcoff)
	} else {
		m.Src.onData(&p)
	}
	if !math.IsInf(timeout, 1) {
		n.Sim.At(n.Sim.T+timeout, func() { n.attempt(m) })
	}
}

func (n *Net) count(p *Packet, tries int) {
	switch p.Kind {
	case REP:
		n.Ctl[0] += float64(tries)
		n.Ctl[1] += float64(tries) * float64(p.Size)
	case DATA:
		n.Msgs[p.Mid].Tx += int32(tries)
	case ACK:
		n.Msgs[p.Mid].Atx += int32(tries)
	case CTL:
		c := &n.PCtl[p.Proto][p.Sub]
		c[0] += float64(tries)
		c[1] += float64(tries) * float64(p.Size)
	}
}

// drop 按 (算法, 包类型, 原因) 计数。
func (n *Net) drop(p *Packet, why uint8) {
	if n.Drops == nil {
		n.Drops = make([][nKind][nWhy]int64, len(n.Algos)+1)
	}
	i := len(n.Algos)
	if p.Mid >= 0 {
		m := n.Msgs[p.Mid]
		i = int(m.Algo)
		if p.Kind == DATA {
			m.Why = why
		}
	}
	n.Drops[i][p.Kind][why]++
}

func (n *Net) Run(until float64) {
	if !n.snapped {
		n.snapped = true
		n.Sim.At(0, n.snap)
	}
	n.Sim.Run(until)
}

// ---------------- 全知信息：只给基线和统计用，普通算法不要碰 ----------------

type halfEdge struct {
	v int32
	w float64
}

type heapEnt struct {
	d  float64
	id int32
}

// spf：g 是对称的邻接表。从 dst 往外做 Dijkstra，返回 dist（x 到 dst 的代价）和 nh（x 的下一跳节点编号，-1 表示没有）。
func spf(g [][]halfEdge, dst int32) ([]float64, []int32) {
	dist, nh := make([]float64, len(g)), make([]int32, len(g))
	for i := range dist {
		dist[i], nh[i] = Inf, -1
	}
	dist[dst] = 0
	pq := []heapEnt{{0, dst}}
	less := func(a, b heapEnt) bool { return a.d < b.d || (a.d == b.d && a.id < b.id) }
	for len(pq) > 0 {
		e := pq[0]
		k := len(pq) - 1
		pq[0] = pq[k]
		pq = pq[:k]
		for i := 0; ; {
			l, r, m := 2*i+1, 2*i+2, i
			if l < k && less(pq[l], pq[m]) {
				m = l
			}
			if r < k && less(pq[r], pq[m]) {
				m = r
			}
			if m == i {
				break
			}
			pq[i], pq[m] = pq[m], pq[i]
			i = m
		}
		if e.d > dist[e.id] {
			continue
		}
		for _, h := range g[e.id] {
			if d := e.d + h.w; d < dist[h.v] {
				dist[h.v], nh[h.v] = d, e.id
				pq = append(pq, heapEnt{d, h.v})
				for i := len(pq) - 1; i > 0; {
					p := (i - 1) / 2
					if !less(pq[i], pq[p]) {
						break
					}
					pq[i], pq[p] = pq[p], pq[i]
					i = p
				}
			}
		}
	}
	return dist, nh
}

type hopKey struct {
	dst, size int32
}

type oracle struct {
	ver int64
	g   map[int32][][]halfEdge // 按 size
	nh  map[hopKey][]int32
	sg  map[int32][][]halfEdge
	snh map[hopKey][]int32
	rc  map[hopKey][]bool
}

func (n *Net) snap() {
	n.t0 = make([]bool, len(n.Links))
	for i, l := range n.Links {
		n.t0[i] = l.Up
	}
}

func (n *Net) inT0(l *Link) bool { return int(l.ID) < len(n.t0) && n.t0[l.ID] }

// Reach：t=0 的拓扑里 a 能不能到 b（只走装得下的边）。
func (n *Net) Reach(a, b *Node, size int) bool {
	if n.orc.rc == nil {
		n.orc.rc = map[hopKey][]bool{}
	}
	k := hopKey{a.ID, int32(size)}
	seen, ok := n.orc.rc[k]
	if !ok {
		seen = make([]bool, len(n.Nodes))
		seen[a.ID] = true
		st := []*Node{a}
		for len(st) > 0 {
			x := st[len(st)-1]
			st = st[:len(st)-1]
			for _, l := range x.Out {
				if n.inT0(l) && int32(HDR+size) <= l.K.MTU && !seen[l.B.ID] {
					seen[l.B.ID] = true
					st = append(st, l.B)
				}
			}
		}
		n.orc.rc[k] = seen
	}
	return seen[b.ID]
}

// simple：能装下 size 字节的边里，每对节点只留延迟最低的一条 → 无向简单图。
func (n *Net) simple(live bool, size int32) [][]halfEdge {
	N := len(n.Nodes)
	w := make([]float64, N*N)
	for i := range w {
		w[i] = Inf
	}
	for _, l := range n.Links {
		if size <= l.K.MTU && ((live && l.Up) || (!live && n.inT0(l))) {
			a, b := int(l.A.ID), int(l.B.ID)
			if l.K.Delay < w[a*N+b] {
				w[a*N+b], w[b*N+a] = l.K.Delay, l.K.Delay
			}
		}
	}
	g := make([][]halfEdge, N)
	for a := 0; a < N; a++ {
		for b := 0; b < N; b++ {
			if w[a*N+b] < Inf {
				g[a] = append(g[a], halfEdge{int32(b), w[a*N+b]})
			}
		}
	}
	return g
}

// Hop：简单图上按延迟的最短路，返回 u 去 dst 的下一跳出边；live=false 用 t=0 快照。没有返回 nil。
func (n *Net) Hop(u, dst *Node, size int32, live bool) *Link {
	o := &n.orc
	if live && (o.nh == nil || o.ver != n.Ver) { // 拓扑变了，实时的缓存全部作废
		o.ver, o.g, o.nh = n.Ver, map[int32][][]halfEdge{}, map[hopKey][]int32{}
	}
	if !live && o.snh == nil {
		o.sg, o.snh = map[int32][][]halfEdge{}, map[hopKey][]int32{}
	}
	gm, hm := o.g, o.nh
	if !live {
		gm, hm = o.sg, o.snh
	}
	k := hopKey{dst.ID, size}
	nh, ok := hm[k]
	if !ok {
		g, ok := gm[size]
		if !ok {
			g = n.simple(live, size)
			gm[size] = g
		}
		_, nh = spf(g, dst.ID)
		hm[k] = nh
	}
	v := nh[u.ID]
	if v < 0 {
		return nil
	}
	var best *Link
	for _, l := range u.Out {
		if l.B.ID == v && size <= l.K.MTU && ((live && l.Up) || (!live && n.inT0(l))) && (best == nil || l.K.Delay < best.K.Delay) {
			best = l
		}
	}
	return best
}
