package main

import "math"

// Rng：splitmix64。一个 uint64 的状态，可以放在栈上，创建不花钱。
type Rng struct{ s uint64 }

func mix64(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

// NewRng 由一串整数确定一条随机流：同样的整数得到同样的流。
func NewRng(ids ...uint64) Rng {
	s := uint64(0x243F6A8885A308D3)
	for _, v := range ids {
		s = mix64(s ^ v)
	}
	return Rng{s}
}

func (r *Rng) U64() uint64 { r.s += 0x9E3779B97F4A7C15; return mix64(r.s - 0x9E3779B97F4A7C15) }

// Float 返回 (0,1) 上的均匀随机数。
func (r *Rng) Float() float64 { return (float64(r.U64()>>11) + 0.5) / (1 << 53) }

func (r *Rng) Intn(n int) int { return int(r.U64() % uint64(n)) }

func (r *Rng) Uniform(a, b float64) float64 { return a + (b-a)*r.Float() }

// Exp 返回均值为 mean 的指数分布。
func (r *Rng) Exp(mean float64) float64 {
	if mean <= 0 {
		return 0
	}
	return -mean * math.Log(r.Float())
}

// Pareto 返回 Lomax(α)：均值 1/(α-1)，和 numpy 的 pareto 一样。
func (r *Rng) Pareto(alpha float64) float64 { return math.Pow(r.Float(), -1/alpha) - 1 }

func (r *Rng) Normal() float64 {
	return math.Sqrt(-2*math.Log(r.Float())) * math.Cos(2*math.Pi*r.Float())
}

// Perm 返回 0..n-1 的随机排列。
func (r *Rng) Perm(n int) []int {
	p := make([]int, n)
	for i := range p {
		j := r.Intn(i + 1)
		p[i], p[j] = p[j], i
	}
	return p
}
