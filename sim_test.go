package main

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestRandK(t *testing.T) {
	a := makeAlgo("RandK", Args{"k": 2, "r": 1, "to": 0.5})
	for n := 0; n <= 3; n++ {
		c := &Ctx{}
		for i := 0; i < n; i++ {
			c.Cands = append(c.Cands, Cand{L: &Link{ID: int32(i)}})
		}
		r := NewRng(42)
		a.Forward(c, &r)
		if len(c.picks) != min(n, 2) || (len(c.picks) == 2 && c.picks[0] == c.picks[1]) {
			t.Fatalf("%d candidates, invalid selection %v", n, c.picks)
		}
	}
	for n := 0; n < 3; n++ {
		ttl, timeout, ok := a.Retry(n, 8)
		if ttl != 8 || timeout != 0.5 || ok != (n <= 1) {
			t.Fatalf("attempt %d returned %d, %g, %t", n, ttl, timeout, ok)
		}
	}
}

func TestExampleConfigs(t *testing.T) {
	paths, err := filepath.Glob("configs/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("cannot find example configs: %v", err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			c := loadConfig(path)
			for i, a := range loadAlgos(c) {
				got := runOne(c, job{seed: 1, only: i}, true)
				if len(got.runs) != 1 || len(got.msgs) == 0 {
					t.Errorf("%s produced no results", a.Info().Name)
				}
			}
		})
	}
}

func TestReproducibleTraffic(t *testing.T) {
	c := loadConfig("configs/home.json")
	c.Mix = "random"
	j := job{seed: 7, only: -1}
	a, b := runOne(c, j, true), runOne(c, j, true)
	if len(a.msgs) == 0 || !reflect.DeepEqual(a.msgs, b.msgs) {
		t.Fatal("same seed did not reproduce the message trace")
	}
}
