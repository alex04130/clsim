// clsim：混合链路网络上的转发算法模拟器（Go 版）。
//
//	clsim run configs/home.json [-j 并发数] [-o 输出目录] [-mix each|random|mixed|solo] [-seeds N] [-msgs]
//	clsim check
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("用法: clsim run 配置.json [-j N] [-o 目录] [-mix each|random|mixed|solo] [-seeds N] [-msgs]\n      clsim check")
		return
	}
	switch os.Args[1] {
	case "list":
		mustOK(json.NewEncoder(os.Stdout).Encode(algorithmNames()))
	case "collect":
		collect(os.Args[2:])
	case "check":
		check()
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		j := fs.Int("j", runtime.NumCPU(), "同时跑几次模拟")
		out := fs.String("o", "", "输出目录")
		mix := fs.String("mix", "", "each / random / mixed / solo")
		seeds := fs.Int("seeds", 0, "seed 个数")
		start := fs.Int("start", 0, "从指定 seed 开始")
		msgs := fs.Bool("msgs", false, "另外写 msgs.csv（每条消息一行，文件很大）")
		prof := fs.String("cpuprofile", "", "写 CPU profile 到这个文件")
		var cfg string
		args := os.Args[2:]
		if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
			cfg, args = args[0], args[1:]
		}
		fs.Parse(args)
		if cfg == "" {
			cfg = fs.Arg(0)
		}
		if cfg == "" {
			fmt.Fprintln(os.Stderr, "用法: clsim run 配置.json [选项]")
			os.Exit(2)
		}
		if *prof != "" {
			f, err := os.Create(*prof)
			if err != nil {
				panic(err)
			}
			defer f.Close()
			if err := pprof.StartCPUProfile(f); err != nil {
				panic(err)
			}
			defer pprof.StopCPUProfile()
		}
		cmdRun(cfg, *j, *out, *mix, *seeds, *msgs, *start)
	case "help", "-h", "--help":
		fmt.Println("clsim check\nclsim list\nclsim collect -h\nclsim run 配置.json [选项]\nclsim run -h")
	default:
		fmt.Fprintln(os.Stderr, "未知命令，请使用 clsim help 查看用法")
		os.Exit(2)
	}
}
