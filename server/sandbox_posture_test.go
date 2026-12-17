//go:build linux

package server

import "testing"

func TestParseProcStatus(t *testing.T) {
	raw := "Name:\tblade\nCapEff:\t0000000000000000\nCapPrm:\t0000000000000000\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\nSeccomp:\t2\n"
	p := parseProcStatus(raw)
	if p.CapEff != "0000000000000000" || p.CapPrm != "0000000000000000" || p.CapAmb != "0000000000000000" || p.NoNewPrivs != 1 || p.Seccomp != 2 {
		t.Fatalf("unexpected posture: %+v", p)
	}
}
