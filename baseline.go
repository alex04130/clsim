// 基线和参照。Static 和 Dijkstra 用全知信息（net.Hop），只作参照。
package main

import "math"

func init() {
	Register("Local", func(a Args) Algo { return &Local{a.Base()} })
	Register("Static", func(a Args) Algo { return &Static{a.Base(), false, false} })
	Register("Dijkstra", func(a Args) Algo { return &Static{a.Base(), true, false} })
	Register("DijkstraK", func(a Args) Algo { return &Static{a.Base(), true, true} })
	Register("Flood", func(a Args) Algo { return &Flood{a.Base(), a.I("r", 0), a.F("to", Inf)} })
}

// Local：本地单路径。选估计代价最低的一条边；不知道怎么去 dst 时退回到边本身最好的一条。
type Local struct{ Base }

func (s *Local) Forward(c *Ctx, r *Rng) {
	var best *Link
	bc, known := Inf, false
	for i := range c.Cands {
		x := &c.Cands[i]
		k := !math.IsInf(x.Cost, 1)
		v := x.Cost
		if !k {
			v = x.Delay / (1 - math.Min(x.Loss, .999))
		}
		if best == nil || (k && !known) || (k == known && v < bc) {
			best, bc, known = x.L, v, k
		}
	}
	if best != nil {
		c.Pick(best)
	}
}

// Static：静态路由表，t=0 的拓扑里 MTU 够的边按最低延迟合并成无向简单图，算一次不再更新。
// live=true 就是 Dijkstra：全知单路径参照，每一跳按当前真实拓扑重算。只发一份，丢了就丢了，所以不是上限。
// par=true 是 Dijkstra-k：到下一跳有两条以上平行承载时，每条各发一份。
type Static struct {
	Base
	live, par bool
}

func (s *Static) Forward(c *Ctx, r *Rng) {
	l := c.Net.Hop(c.Node, c.Dst(), c.P.Size, s.live)
	c.Why = WNopath // 此刻真的没有通路
	if l == nil {
		return
	}
	if !s.par {
		c.Pick(l)
		return
	}
	for _, x := range c.Node.Out {
		if x.B == l.B && x.Up && c.P.Size <= x.K.MTU {
			c.Pick(x)
		}
	}
}

// Flood：参照，每一跳发给所有候选边。R 次重启，每次超时 To 秒。开销的上限。
type Flood struct {
	Base
	R  int
	To float64
}

func (s *Flood) Forward(c *Ctx, r *Rng) {
	for i := range c.Cands {
		c.Pick(c.Cands[i].L)
	}
}

func (s *Flood) Retry(n, ttl int) (int, float64, bool) { return ttl, s.To, n <= s.R }
