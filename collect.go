package main

import (
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"flag"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// A group is one independent network. Solo groups have one algorithm.
type trialGroup struct {
	Algos []AlgoCfg
}
type experiment struct {
	Scenario string
	Config   Config
	Deadline float64
	Groups   []trialGroup
}
type gzCSV struct {
	file *os.File
	zip  *gzip.Writer
	csv  *csv.Writer
}

func mustOK(err error) {
	if err != nil {
		panic(err)
	}
}
func newTable(dir, name string, header []string) *gzCSV {
	f, err := os.Create(filepath.Join(dir, name+".csv.gz"))
	mustOK(err)
	z, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
	mustOK(err)
	w := &gzCSV{f, z, csv.NewWriter(z)}
	w.row(header)
	return w
}
func (w *gzCSV) row(v []string) { mustOK(w.csv.Write(v)) }
func (w *gzCSV) finish() {
	w.csv.Flush()
	mustOK(w.csv.Error())
	mustOK(w.zip.Close())
	mustOK(w.file.Close())
}
func num(x float64) string {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return ""
	}
	return strconv.FormatFloat(x, 'g', -1, 64)
}
func countText(x int) string { return strconv.Itoa(x) }
func ratio(x, y int) string {
	if y == 0 {
		return ""
	}
	return num(float64(x) / float64(y))
}
func positive(s int) string {
	if s < 0 {
		return ""
	}
	return countText(s)
}

const prefix = "mode scenario rate algo k r ttl deadline_s"
const metrics = "seed offered n unreach delivered ack_count del_on_time ack_on_time del_pre_stop ack_pre_stop giveups data_tx ack_tx dup_count hop_sum attempt_count delivery acked delivery_deadline ack_deadline del_before_stop ack_before_stop gave_up tx_per_del dups hops attempts p50 p95 p99 p999 ack_p50 ack_p95 ack_p99 ctl_Bps proto_Bps"
const events = "seed ev src dst size t0 reach delivered acked del_on_time ack_on_time late gave_up delay ack_delay att_del attempts hops tx atx dups last_drop"

var cuts = func() []float64 {
	out := []float64{0}
	for e := -4; e <= 2; e++ {
		for j := 0; j < 24; j++ {
			out = append(out, math.Pow(10, float64(e)+float64(j)/24))
		}
	}
	return append(out, 1000)
}()

type observations struct {
	head, row []string
	hist      [2][]int
	messages  [][]string
}

func measure(ms []*Msg, seed int, head []string, deadline, ctl, proto float64, details bool) observations {
	var o observations
	o.head = head
	var n, ack, dt, at, pre, apre, stop, tx, atx, dup, hops, attempts int
	var first, started [4]int // Indices 0..2 are exact. Index 3 combines all later attempts.
	var d, a []float64
	for _, m := range ms {
		ok, got := m.TDel >= 0, m.TAck >= 0
		onD, onA := ok && m.TDel <= m.T0+deadline, got && m.TAck <= m.T0+deadline
		if details {
			delay, ad, why := "", "", ""
			if ok {
				delay = num(m.TDel - m.T0)
			}
			if got {
				ad = num(m.TAck - m.T0)
			}
			if m.Why != WNone {
				why = whyName[m.Why]
			}
			o.messages = append(o.messages, []string{countText(seed), countText(int(m.Ev)), m.Src.Name, m.Dst.Name, countText(int(m.Size)), num(m.T0), countText(b2i(m.Reach)), countText(b2i(ok)), countText(b2i(got)), countText(b2i(onD)), countText(b2i(onA)), countText(b2i(m.Late)), countText(b2i(m.GaveUp)), delay, ad, countText(int(m.AttDel)), countText(int(m.Att) + 1), countText(int(m.Hops)), countText(int(m.Tx)), countText(int(m.Atx)), countText(int(m.Dups)), why})
		}
		if !m.Reach {
			continue
		}
		n++
		tx += int(m.Tx)
		atx += int(m.Atx)
		dup += int(m.Dups)
		attempts += int(m.Att) + 1
		for j := 0; j <= min(int(m.Att), len(started)-1); j++ {
			started[j]++
		}
		if ok {
			d = append(d, m.TDel-m.T0)
			hops += int(m.Hops)
			first[min(int(m.AttDel), len(first)-1)]++
			pre += b2i(!m.Late)
		}
		if got {
			a = append(a, m.TAck-m.T0)
			ack++
			apre += b2i(!m.GaveUp)
		}
		dt += b2i(onD)
		at += b2i(onA)
		stop += b2i(m.GaveUp)
	}
	sort.Float64s(d)
	sort.Float64s(a)
	for k, series := range [][]float64{d, a} {
		o.hist[k] = make([]int, len(cuts)+1)
		for _, v := range series {
			o.hist[k][sort.SearchFloat64s(cuts, v)]++
		}
	}
	for _, x := range []int{seed, len(ms), n, len(ms) - n, len(d), ack, dt, at, pre, apre, stop, tx, atx, dup, hops, attempts} {
		o.row = append(o.row, countText(x))
	}
	for _, x := range []int{len(d), ack, dt, at, pre, apre, stop} {
		o.row = append(o.row, ratio(x, n))
	}
	o.row = append(o.row, ratio(tx, len(d)), ratio(dup, n), ratio(hops, len(d)), ratio(attempts, n))
	for _, p := range []float64{50, 95, 99, 99.9} {
		o.row = append(o.row, num(pct(d, p)))
	}
	for _, p := range []float64{50, 95, 99} {
		o.row = append(o.row, num(pct(a, p)))
	}
	o.row = append(o.row, num(ctl), num(proto))
	total := 0
	for i, v := range first {
		total += v
		o.row = append(o.row, countText(started[i]), countText(v), ratio(v, n), ratio(total, n), ratio(v, started[i]))
	}
	return o
}
func runGroup(exp *experiment, g trialGroup, seed int, detail bool) []observations {
	c := exp.Config
	c.Algos = g.Algos
	algos := loadAlgos(&c)
	only := -1
	if c.Mix == "solo" {
		only = 0
	}
	net := build(&c, uint64(seed), algos, only, false)
	net.Run(c.end())
	parts := make([][]*Msg, len(algos))
	for _, m := range net.Msgs {
		parts[m.Algo] = append(parts[m.Algo], m)
	}
	proto := map[Algo]float64{}
	for i, p := range net.protos {
		for _, counter := range net.PCtl[i] {
			proto[p] += counter[1] / c.end()
		}
	}
	out := make([]observations, len(algos))
	for i, algo := range algos {
		arg := Args(g.Algos[i].Args)
		head := []string{c.Mix, exp.Scenario, num(c.Rate), algo.Info().Name, positive(arg.I("k", -1)), positive(arg.I("r", -1)), positive(algo.Info().TTL), num(exp.Deadline)}
		out[i] = measure(parts[i], seed, head, exp.Deadline, net.Ctl[1]/c.end(), proto[algo], detail)
	}
	return out
}
func collect(args []string) {
	fs := flag.NewFlagSet("collect", flag.ExitOnError)
	path := fs.String("plan", "", "JSON plan")
	out := fs.String("o", "", "new output folder")
	start := fs.Int("start", 0, "first seed")
	n := fs.Int("seeds", 1, "batch size")
	j := fs.Int("j", runtime.NumCPU(), "workers")
	details := fs.Int("details", 0, "write raw messages for seeds below this bound")
	fs.Parse(args)
	var e experiment
	b, err := os.ReadFile(*path)
	mustOK(err)
	mustOK(json.Unmarshal(b, &e))
	c := &e.Config
	if *j < 1 || *n < 1 || *start < 0 || *out == "" || e.Deadline <= 0 || c.drain() < e.Deadline || c.Rate <= 0 || c.T <= Warm || len(c.Sizes) == 0 || len(e.Groups) == 0 || (c.Mix != "solo" && c.Mix != "mixed") {
		panic("invalid collection plan")
	}
	for _, g := range e.Groups {
		if len(g.Algos) == 0 || (c.Mix == "solo" && len(g.Algos) != 1) {
			panic("bad group")
		}
		names := map[string]bool{}
		for _, a := range g.Algos {
			r := Args(a.Args).I("r", 0)
			if r < 0 || r > 32767 || len(a.Grid) > 0 || names[a.Name] || a.Name == "" || Args(a.Args).I("ttl", 16) < 1 {
				panic("invalid algorithm in plan")
			}
			names[a.Name] = true
		}
	}
	mustOK(os.MkdirAll(*out, 0755))
	hdr := strings.Fields(prefix + " " + metrics)
	for i := 0; i < 4; i++ {
		for _, k := range []string{"started", "first", "share", "through", "yield"} {
			hdr = append(hdr, k+"_"+[]string{"0", "1", "2", "3plus"}[i])
		}
	}
	w := newTable(*out, "runs", hdr)
	h := newTable(*out, "tails", strings.Fields(prefix+" kind upper_s count"))
	var raw *gzCSV
	if *start < *details {
		raw = newTable(*out, "messages", strings.Fields(prefix+" "+events))
	}
	// Work in bounded seed-major windows. Slots restore deterministic output order.
	type key struct{ g, i int }
	sums := map[key]*observations{}
	total := len(e.Groups) * (*n)
	window := max(16, 4*(*j))
	if raw != nil {
		window = max(4, *j)
	}
	queue := make(chan int, *j)
	var wg sync.WaitGroup
	slots := make([][]observations, window)
	for worker := 0; worker < *j; worker++ {
		go func() {
			for id := range queue {
				s := *start + id/len(e.Groups)
				slots[id%window] = runGroup(&e, e.Groups[id%len(e.Groups)], s, s < *details)
				wg.Done()
			}
		}()
	}
	for pos := 0; pos < total; pos += window {
		to := min(total, pos+window)
		wg.Add(to - pos)
		for id := pos; id < to; id++ {
			queue <- id
		}
		wg.Wait()
		for id := pos; id < to; id++ {
			for i, v := range slots[id%window] {
				if len(v.head)+len(v.row) != len(hdr) {
					panic("CSV header mismatch")
				}
				w.row(append(v.head, v.row...))
				for _, r := range v.messages {
					raw.row(append(v.head, r...))
				}
				idx := key{id % len(e.Groups), i}
				if p := sums[idx]; p != nil {
					for k, bins := range v.hist {
						for q, x := range bins {
							p.hist[k][q] += x
						}
					}
				} else {
					sums[idx] = &observations{head: v.head, hist: v.hist}
				}
			}
			slots[id%window] = nil
		}
	}
	close(queue)
	for ii, g := range e.Groups {
		for i := range g.Algos {
			v := sums[key{ii, i}]
			for k, bins := range v.hist {
				for q, x := range bins {
					if x == 0 {
						continue
					}
					label := "inf"
					if q < len(cuts) {
						label = num(cuts[q])
					}
					h.row(append(v.head, []string{[]string{"delivery", "ack"}[k], label, countText(x)}...))
				}
			}
		}
	}
	w.finish()
	h.finish()
	if raw != nil {
		raw.finish()
	}
}
