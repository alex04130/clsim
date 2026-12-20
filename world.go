// 链路类型、设备类型、预设拓扑、随机生成器。
package main

import "fmt"

// 标称参数。带宽是基准值，已经按“模拟里的负载”定标（比真实设备低一个量级），这样每秒几十条消息就能看到拥塞。
var KINDS = map[string]Kind{
	"eth":  {MTU: 65535, BW: 10e6, Delay: .001, Jitter: .0002, Loss: .001, ARQ: 3, Detect: .05, Buf: 262144},
	"uart": {MTU: 4096, BW: 100e3, Delay: .0005, Jitter: .0001, Loss: .001, ARQ: 3, Detect: .05, Buf: 16384},
	"wifi": {MTU: 65535, BW: 2e6, Delay: .004, Jitter: .004, Loss: .05, ARQ: 3, Detect: 1, Buf: 262144},
	"ble":  {MTU: 4096, BW: 20e3, Delay: .03, Jitter: .015, Loss: .08, ARQ: 3, Detect: 3, Buf: 16384, UpMean: 60, DownMean: 3},
	"inet": {MTU: 65535, BW: 1e6, Delay: .04, Jitter: .01, Loss: .01, ARQ: 3, Detect: 3, Buf: 262144},
	"cell": {MTU: 65535, BW: 500e3, Delay: .08, Jitter: .03, Loss: .03, ARQ: 3, Detect: 3, Buf: 131072, UpMean: 60, DownMean: 5},
	"lora": {MTU: 255, BW: 500, Delay: .5, Jitter: .1, Loss: .15, ARQ: 0, Detect: 30, Buf: 2048},
	"sat":  {MTU: 340, BW: 240, Delay: .7, Jitter: .05, Loss: .10, ARQ: 0, Detect: 10, Buf: 2048, UpMean: 120, DownMean: 10},
}

// Dev 按设备类型建节点：IoT/Watch 只知道邻居、内存小、偶尔掉线；Phone/Laptop 会移动（Places 由调用方填）。
func (n *Net) Dev(class, name string) *Node {
	x := n.Node(class, name)
	switch class {
	case "IoT":
		x.Multihop, x.Mem, x.UpMean, x.DownMean = false, 65536, 300, 5
	case "Watch":
		x.Multihop, x.Mem, x.UpMean, x.DownMean = false, 65536, 120, 10
	}
	return x
}

func (n *Net) roamer(class, name string, places [][]Place, dwell []float64) *Node {
	x := n.Dev(class, name)
	x.Places, x.Dwell = places, dwell
	return x
}

var topos = map[string]func(*Net, Args){"home": home, "extreme": extreme, "random": random}

// home：家里局域网 + 公网服务器 + 手机/笔记本移动 + 几块板子。
func home(n *Net, _ Args) {
	lan, inet, cell := n.Seg("home", "wifi", false, 0, 0), n.Seg("inet", "inet", true, 0, 0), n.Seg("cell", "cell", true, 0, 0)
	srv, pc, nas := n.Dev("Server", "server"), n.Dev("PC", "pc"), n.Dev("NAS", "nas")
	e1, e2, e3, far := n.Dev("IoT", "esp1"), n.Dev("IoT", "esp2"), n.Dev("IoT", "esp3"), n.Dev("IoT", "far")
	n.Join(srv, inet, true)
	n.Join(srv, cell, true)
	for _, x := range []*Node{pc, nas} {
		n.Join(x, lan, true)
		n.Join(x, inet, false)
	}
	n.Join(e1, lan, true)
	n.Join(e2, lan, true)
	n.Duplex(pc, nas, "eth")
	n.Duplex(e1, e3, "uart") // esp3 没有 WiFi，挂在 esp1/esp2 后面
	n.Duplex(e2, e3, "ble")
	n.Duplex(e2, far, "lora") // 室外传感器，只有 LoRa
	n.Duplex(nas, far, "lora")
	atHome := []Place{{"home", true}, {"inet", false}}
	ph := n.roamer("Phone", "phone", [][]Place{atHome, {{"cell", false}}, {}}, []float64{120, 60, 20})
	n.roamer("Laptop", "mac", [][]Place{atHome, {{"inet", false}}, {}}, []float64{200, 200, 30})
	n.Duplex(ph, n.Dev("Watch", "watch"), "ble")
}

// extreme：LoRa 经卫星的极端路径 sensor -lora- gw -sat- ground -inet- server；另一条经蜂窝。
func extreme(n *Net, _ Args) {
	inet, cell := n.Seg("inet", "inet", true, 0, 0), n.Seg("cell", "cell", true, 0, 0)
	srv, pc, ground := n.Dev("Server", "server"), n.Dev("PC", "pc"), n.Dev("PC", "ground")
	sensor, gw, gw2 := n.Dev("IoT", "sensor"), n.Dev("IoT", "gw"), n.Dev("IoT", "gw2")
	sensor.UpMean, gw.Multihop, gw2.Multihop = 0, true, true
	n.Join(srv, inet, true)
	n.Join(srv, cell, true)
	n.Join(pc, inet, false)
	n.Join(ground, inet, false)
	n.Join(gw2, cell, false)
	n.Duplex(sensor, gw, "lora")
	n.Duplex(sensor, gw2, "lora")
	n.Duplex(gw, ground, "sat")
}

// random：生成器。sites 个内网，每个 per 台固定设备；servers 台公网服务器；phones 台手机在内网/蜂窝/离线间移动。
// lan_up / lan_down 给了就让内网整体断网。
func random(n *Net, a Args) {
	sites, per, servers, phones := a.I("sites", 4), a.I("per", 6), a.I("servers", 2), a.I("phones", 6)
	pIoT, pP2P, pLora, pWatch := a.F("p_iot", .5), a.F("p_p2p", .3), a.F("p_lora", .3), a.F("p_watch", .5)
	r := &n.trng
	inet, cell := n.Seg("inet", "inet", true, 0, 0), n.Seg("cell", "cell", true, 0, 0)
	for i := 0; i < servers; i++ {
		srv := n.Dev("Server", fmt.Sprintf("srv%d", i))
		n.Join(srv, inet, true)
		n.Join(srv, cell, true)
	}
	iots := make([][]*Node, sites)
	for i := 0; i < sites; i++ {
		lan := n.Seg(fmt.Sprintf("lan%d", i), "wifi", false, a.F("lan_up", 0), a.F("lan_down", 0))
		for j := 0; j < per; j++ {
			var x *Node
			if j > 0 && r.Float() < pIoT {
				x = n.Dev("IoT", fmt.Sprintf("iot%d.%d", i, j))
				iots[i] = append(iots[i], x)
			} else {
				class := "PC"
				if j == 0 {
					class = "NAS"
				}
				x = n.Dev(class, fmt.Sprintf("pc%d.%d", i, j))
				n.Join(x, inet, false)
			}
			n.Join(x, lan, true)
		}
		for p := range iots[i] { // 板子之间的直连
			for q := 0; q < p; q++ {
				if r.Float() < pP2P {
					kind := "uart"
					if r.Float() < .5 {
						kind = "ble"
					}
					n.Duplex(iots[i][p], iots[i][q], kind)
				}
			}
		}
	}
	for i := 0; i < sites && sites > 1; i++ { // 跨内网的 LoRa
		p, q := iots[i], iots[(i+1)%sites]
		if len(p) > 0 && len(q) > 0 && r.Float() < pLora {
			n.Duplex(p[r.Intn(len(p))], q[r.Intn(len(q))], "lora")
		}
	}
	for i := 0; i < phones; i++ {
		h, o := 0, 0
		if sites > 1 {
			h = r.Intn(sites)
			o = (h + 1 + r.Intn(sites-1)) % sites
		}
		at := func(k int) []Place { return []Place{{fmt.Sprintf("lan%d", k), true}, {"inet", false}} }
		ph := n.roamer("Phone", fmt.Sprintf("phone%d", i), [][]Place{at(h), {{"cell", false}}, at(o), {}}, []float64{120, 60, 120, 20})
		if r.Float() < pWatch {
			n.Duplex(ph, n.Dev("Watch", fmt.Sprintf("watch%d", i)), "ble")
		}
	}
}
