package session

import (
	"testing"
	"time"
)

func TestHistoryMaskWithReorderingAndGaps(t *testing.T) {
	var h packetHistory
	now := time.Now()
	seen := map[uint32]bool{}
	var largest uint32
	for _, n := range []uint32{4, 2, 3, 3, 68, 5, 70, 69, 140, 76, 75, 2188, 140, 2187} {
		wantNew := !seen[n] && (n >= largest || largest-n < receiveHistory)
		if got := h.add(n, now); got != wantNew {
			t.Fatalf("add %d = %t, want %t", n, got, wantNew)
		}
		seen[n] = true
		largest = max(largest, n)
		var want uint64
		for i := uint32(1); i <= 64 && i < largest; i++ {
			if seen[largest-i] {
				want |= uint64(1) << (i - 1)
			}
		}
		gotLargest, got, _ := h.ack(now)
		if gotLargest != largest || got != want {
			t.Fatalf("after %d got (%d, %x), want (%d, %x)", n, gotLargest, got, largest, want)
		}
	}
}

var historyBenchmarkMask uint64

func BenchmarkHistoryAddAndACK(b *testing.B) {
	var h packetHistory
	now := time.Now()
	for i := 0; i < b.N; i++ {
		h.add(uint32(i+1), now)
		_, historyBenchmarkMask, _ = h.ack(now)
	}
}
