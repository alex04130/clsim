// 算法接口。框架每一跳调 Forward，每次 attempt 之前调 Retry。
//
// Forward(c, r)：
//
//	c.Cands  已过滤的候选出边（认为在线、MTU 够、缓冲区放得下、不回上一跳），字段见 Cand
//	         链路的标称属性直接读：x.L.Kind / x.L.K.BW / x.L.K.MTU
//	c.P.Hop  c.P.TTL  c.P.Att  c.Dst()  c.Node  c.Now
//	选边用 c.Pick(x.L)，可以选多条；一条都不选时包被丢弃，原因记为 c.Why（默认 WStuck）
//	r        随机数。默认由 (seed, 消息, attempt, 节点) 决定，同一状态必然得到同样的选择；
//	         Base.Global = true 时是一条全局随机流
//
// Retry(n, ttl)：第 n 次 attempt 之前调用（n=0 是首发，ttl 是上一次用的 TTL）。
//
//	返回 (这次的 TTL, 超时秒数, 是否继续)。超时为 Inf 表示不设定时器；不继续表示放弃。
package main

import (
	"fmt"
	"sort"
	"strings"
)

type Algo interface {
	Info() *Base
	Forward(c *Ctx, r *Rng)
	Retry(n, ttl int) (int, float64, bool)
}

// Base：嵌进自己的算法里，提供名字、TTL 和默认的 Retry（只发一次）。
type Base struct {
	Name   string
	Tag    []KV // 配置里给的参数，原样写进结果
	TTL    int  // 第一次 attempt 的 TTL
	Global bool // true：用全局随机流，而不是按 (消息, attempt, 节点) 取种子
}

func (b *Base) Info() *Base                           { return b }
func (b *Base) Retry(n, ttl int) (int, float64, bool) { return ttl, Inf, n == 0 }

// Proto：带协议的算法（OSPF 之类）额外实现这个接口：自己发控制包、维护每个节点的状态。
type Proto interface {
	Algo
	Subs() []string                    // 控制包的子类型名字，开销按它分开统计
	Attach(net *Net, slot int)         // 建网后调一次：建状态、挂定时器；发包用 net.SendCtl(slot, ...)
	OnCtl(n *Node, p *Packet, l *Link) // n 从 l 收到协议包
	OnNote(n *Node, l *Link)           // 承载层通知 n：出边 l 通了/断了（看 l.Est.Up）
	OnPower(n *Node, on bool)          // n 开机/关机
	Finish(net *Net) []KV              // 模拟结束：返回自己的统计
}

type KV struct {
	K string
	V any
}

// Args：配置里 args 和 grid 给的参数。
type Args map[string]any

func (a Args) F(k string, def float64) float64 {
	switch v := a[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return def
}
func (a Args) I(k string, def int) int { return int(a.F(k, float64(def))) }
func (a Args) B(k string, def bool) bool {
	if v, ok := a[k].(bool); ok {
		return v
	}
	return def
}
func (a Args) S(k, def string) string {
	if v, ok := a[k].(string); ok {
		return v
	}
	return def
}

// Base 按参数建一个 Base：ttl 默认 16，global 默认 false。
func (a Args) Base() Base {
	ks := make([]string, 0, len(a))
	for k := range a {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	b := Base{TTL: a.I("ttl", 16), Global: a.B("global", false)}
	for _, k := range ks {
		b.Tag = append(b.Tag, KV{k, a[k]})
	}
	return b
}

type registration struct {
	name string
	make func(Args) Algo
}

var registry = map[string]registration{}

func algorithmNames() []string {
	names := make([]string, 0, len(registry))
	for _, entry := range registry {
		names = append(names, entry.name)
	}
	sort.Strings(names)
	return names
}

// Register 登记一个算法。配置里的 "cls" 取冒号后面的部分，不分大小写，和这里的名字对应。
func Register(name string, mk func(Args) Algo) {
	key := strings.ToLower(name)
	if _, exists := registry[key]; exists || name == "" || strings.Contains(name, ":") {
		panic("invalid or duplicate algorithm name: " + name)
	}
	registry[key] = registration{name, mk}
}

func makeAlgo(cls string, a Args) Algo {
	if i := strings.LastIndex(cls, ":"); i >= 0 {
		cls = cls[i+1:]
	}
	mk, ok := registry[strings.ToLower(cls)]
	if !ok {
		panic(fmt.Sprintf("没有登记过算法 %q", cls))
	}
	return mk.make(a)
}
