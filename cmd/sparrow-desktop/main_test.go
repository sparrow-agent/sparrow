package main

import (
	"github.com/egoist/mygo"
	"testing"
)

func TestGuardStartup(t *testing.T) {
	for _, ending := range []bool{false, true} {
		e := &mygo.QuitEvent{SessionEnding: ending}
		code := 0
		guardStartup(e, func(c int) { code = c })
		if ending && (code != 1 || e.DefaultPrevented()) || !ending && (code != 0 || !e.DefaultPrevented()) {
			t.Fatalf("ending=%t, exit=%d prevented=%t", ending, code, e.DefaultPrevented())
		}
	}
}
