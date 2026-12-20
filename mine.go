// 你的算法写在这里（或者另开 .go 文件，同一个 package）。配置里用 "cls": "名字" 引用，args 从 a 里取。
package main

func init() {
	Register("RandK", func(a Args) Algo { return &RandK{a.Base(), a.I("k", 2), a.I("r", 0), a.F("to", 2.0)} })
}

// RandK：例子。每一跳均匀随机选 K 条边；R 次重启，每次超时 To 秒。
type RandK struct {
	Base
	K, R int
	To   float64
}

func (s *RandK) Forward(c *Ctx, r *Rng) {
	n := len(c.Cands)
	for i, p := range r.Perm(n) {
		if i >= s.K {
			break
		}
		c.Pick(c.Cands[p].L)
	}
}

func (s *RandK) Retry(n, ttl int) (int, float64, bool) { return ttl, s.To, n <= s.R }
