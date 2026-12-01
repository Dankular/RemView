package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func TestAccessUnitFraming(t *testing.T) {
	var stream bytes.Buffer
	unit := []byte{0, 0, 0, 1, 38, 1, 0x80}
	if err := WriteAccessUnit(&stream, unit); err != nil {
		t.Fatal(err)
	}
	got, err := ReadAccessUnit(&stream)
	if err != nil || !bytes.Equal(got, unit) {
		t.Fatalf("read unit = %x, %v", got, err)
	}
	if _, err := ReadAccessUnit(&stream); !errors.Is(err, io.EOF) {
		t.Fatalf("end of stream = %v", err)
	}
}

func TestReadRejectsOversizeAndTruncatedFrames(t *testing.T) {
	oversize := binary.BigEndian.AppendUint32(nil, MaxAccessUnit+1)
	if _, err := ReadAccessUnit(bytes.NewReader(oversize)); !errors.Is(err, ErrAccessUnitSize) {
		t.Fatalf("oversize frame = %v", err)
	}
	if _, err := ReadAccessUnit(bytes.NewReader([]byte{0, 0, 0, 8, 0})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated frame = %v", err)
	}
}

func TestInspectAccessUnitReportsActualChroma(t *testing.T) {
	for _, chroma := range []uint32{1, 3} {
		unit := append([]byte{0, 0, 1, 64, 1, 0x80, 0, 0, 1, 66, 1}, testSPS(chroma)...)
		unit = append(unit, 0, 0, 1, 68, 1, 0x80, 0, 0, 1, 38, 1, 0x80)
		info, err := InspectAccessUnit(unit)
		if err != nil || !info.IDR || !info.Parameters || len(info.Sequence) != 1 {
			t.Fatalf("inspect %d = %+v, %v", chroma, info, err)
		}
		sps := info.Sequence[0]
		if sps.Chroma != uint8(chroma) || sps.Width != 1920 || sps.Height != 1080 || sps.LumaDepth != 8 || sps.ChromaDepth != 8 {
			t.Fatalf("unexpected SPS %+v", sps)
		}
	}
}

func TestInspectRejectsTruncatedSPS(t *testing.T) {
	if _, err := InspectAccessUnit([]byte{0, 0, 1, 66, 1, 0x80}); err == nil {
		t.Fatal("accepted a truncated SPS")
	}
}

func testSPS(chroma uint32) []byte {
	var bits []byte
	put := func(n int, value uint32) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte(value>>i)&1)
		}
	}
	ue := func(value uint32) {
		value++
		n := 0
		for v := value; v > 1; v >>= 1 {
			n++
		}
		put(n, 0)
		put(n+1, value)
	}
	put(4, 0)
	put(3, 0)
	put(1, 1)
	put(24, 0xaa55aa)
	put(24, 0xaa55aa)
	put(24, 0xaa55aa)
	put(24, 0xaa55aa)
	ue(0)
	ue(chroma)
	if chroma == 3 {
		put(1, 0)
	}
	ue(1920)
	ue(1080)
	put(1, 0)
	ue(0)
	ue(0)
	put(1, 1)
	for len(bits)%8 != 0 {
		put(1, 0)
	}
	result := make([]byte, len(bits)/8)
	for i, bit := range bits {
		result[i/8] |= bit << (7 - i%8)
	}
	return result
}
