package main

import (
	"bytes"
	"testing"

	"github.com/Dankular/RemView/runtime/internal/media"
	"github.com/Dankular/RemView/runtime/session"
)

func TestDetailHint(t *testing.T) {
	unit := []byte{0, 0, 0, 1, 38, 1, 0x80}
	format := session.Format{Width: 1920, Height: 1080, FPSNum: 60, FPSDen: 1}
	for _, test := range []struct {
		rate int64
		want byte
	}{{16000, 0}, {12000, 0}, {6000, 12}, {3000, 18}, {64, 24}} {
		got := detailHint(unit, test.rate, format)
		if len(got) != len(unit)+26 || got[len(unit)+24] != test.want || !bytes.Equal(got[:len(unit)], unit) {
			t.Fatalf("rate %d produced %x", test.rate, got)
		}
		info, err := media.InspectAccessUnit(got)
		if err != nil || !info.IDR {
			t.Fatalf("SEI changed IDR detection: %v", err)
		}
	}
	maximum := make([]byte, media.MaxAccessUnit)
	if len(detailHint(maximum, 3000, format)) != len(maximum) {
		t.Fatal("quality hint exceeded access unit limit")
	}
}
