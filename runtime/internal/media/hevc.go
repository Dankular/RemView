// Package media validates capture records and the HEVC profile carried by RemoteView.
package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const MaxAccessUnit = 4 << 20

var ErrAccessUnitSize = errors.New("HEVC access unit is outside the allowed size")

// ReadAccessUnit reads the capture process protocol: a big-endian length and an AU.
func ReadAccessUnit(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > MaxAccessUnit {
		return nil, ErrAccessUnitSize
	}
	unit := make([]byte, size)
	if _, err := io.ReadFull(r, unit); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return unit, nil
}

// WriteAccessUnit emits one framed capture record.
func WriteAccessUnit(w io.Writer, unit []byte) error {
	if len(unit) == 0 || len(unit) > MaxAccessUnit {
		return ErrAccessUnitSize
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(unit)))
	for _, part := range [][]byte{header[:], unit} {
		n, err := w.Write(part)
		if err != nil {
			return err
		}
		if n != len(part) {
			return io.ErrShortWrite
		}
	}
	return nil
}

// Sequence describes the display dimensions and sample layout signaled by an SPS.
type Sequence struct {
	Width, Height          uint32
	Chroma                 uint8
	LumaDepth, ChromaDepth uint8
	SeparateColourPlanes   bool
}

type UnitInfo struct {
	IDR        bool
	Parameters bool
	Sequence   []Sequence
}

// InspectAccessUnit reads NAL types and SPS geometry without copying pixel data.
func InspectAccessUnit(unit []byte) (UnitInfo, error) {
	if len(unit) == 0 || len(unit) > MaxAccessUnit {
		return UnitInfo{}, ErrAccessUnitSize
	}
	begin, prefix := findStartCode(unit)
	if begin < 0 || len(bytes.Trim(unit[:begin], "\x00")) != 0 {
		return UnitInfo{}, errors.New("missing initial HEVC Annex B start code")
	}

	var result UnitInfo
	var sets uint8
	for start := begin + prefix; ; {
		next, nextPrefix := findStartCode(unit[start:])
		end := len(unit)
		if next >= 0 {
			end = start + next
		}
		nal := unit[start:end]
		if len(nal) < 3 || nal[0]&0x80 != 0 || nal[1]&7 == 0 {
			return UnitInfo{}, errors.New("invalid HEVC NAL header or empty payload")
		}
		switch typ := (nal[0] >> 1) & 0x3f; typ {
		case 19, 20:
			result.IDR = true
		case 32:
			sets |= 1
		case 33:
			if len(result.Sequence) == 64 {
				return UnitInfo{}, errors.New("excessive HEVC sequence parameter sets")
			}
			sps, err := parseSPS(nal[2:])
			if err != nil {
				return UnitInfo{}, fmt.Errorf("HEVC SPS: %w", err)
			}
			result.Sequence = append(result.Sequence, sps)
			sets |= 2
		case 34:
			sets |= 4
		}
		if next < 0 {
			break
		}
		start = end + nextPrefix
	}
	result.Parameters = sets == 7
	return result, nil
}

// Require444SDR checks the negotiated 8-bit full-chroma geometry.
func (s Sequence) Require444SDR(width, height uint32) error {
	if s.Width != width || s.Height != height || s.Chroma != 3 ||
		s.LumaDepth != 8 || s.ChromaDepth != 8 || s.SeparateColourPlanes {
		return fmt.Errorf("HEVC SPS has %dx%d, chroma_format_idc=%d, depths=%d/%d, separate planes=%t; expected %dx%d 8-bit 4:4:4",
			s.Width, s.Height, s.Chroma, s.LumaDepth, s.ChromaDepth,
			s.SeparateColourPlanes, width, height)
	}
	return nil
}

func findStartCode(data []byte) (offset, length int) {
	for i := 0; i+2 < len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 {
			continue
		}
		if data[i+2] == 1 {
			return i, 3
		}
		if i+3 < len(data) && data[i+2] == 0 && data[i+3] == 1 {
			return i, 4
		}
	}
	return -1, 0
}

type bitReader struct {
	data []byte
	pos  int
	err  error
}

func (r *bitReader) skip(n int) {
	if r.err != nil {
		return
	}
	if n > len(r.data)*8-r.pos {
		r.err = io.ErrUnexpectedEOF
		return
	}
	r.pos += n
}

func (r *bitReader) read(n int) uint32 {
	start := r.pos
	r.skip(n)
	if r.err != nil {
		return 0
	}
	var v uint32
	for i := start; i < r.pos; i++ {
		v = v<<1 | uint32((r.data[i/8]>>(7-i%8))&1)
	}
	return v
}

func (r *bitReader) ue() uint32 {
	bits := 0
	for r.read(1) == 0 && r.err == nil {
		bits++
		if bits >= 32 {
			r.err = errors.New("unbounded HEVC Exp-Golomb value")
			return 0
		}
	}
	return (uint32(1) << bits) - 1 + r.read(bits)
}

func parseSPS(escaped []byte) (Sequence, error) {
	if len(escaped) > 64<<10 {
		return Sequence{}, errors.New("oversize SPS")
	}
	rbsp := make([]byte, 0, len(escaped))
	zeros := 0
	for _, b := range escaped {
		if zeros == 2 && b == 3 {
			zeros = 0
			continue
		}
		rbsp = append(rbsp, b)
		if b == 0 {
			zeros = min(zeros+1, 2)
		} else {
			zeros = 0
		}
	}
	r := bitReader{data: rbsp}
	r.skip(4)
	layers := int(r.read(3))
	if layers > 6 {
		return Sequence{}, errors.New("invalid HEVC sublayer count")
	}
	r.skip(1 + 96) // Temporal nesting and general profile-tier-level.
	var profiles, levels [6]bool
	for i := 0; i < layers; i++ {
		profiles[i] = r.read(1) != 0
		levels[i] = r.read(1) != 0
	}
	if layers > 0 {
		r.skip((8 - layers) * 2)
	}
	for i := 0; i < layers; i++ {
		if profiles[i] {
			r.skip(88)
		}
		if levels[i] {
			r.skip(8)
		}
	}
	r.ue() // SPS id.
	chroma := r.ue()
	if chroma > 3 {
		return Sequence{}, errors.New("invalid chroma_format_idc")
	}
	separate := chroma == 3 && r.read(1) != 0
	width, height := r.ue(), r.ue()
	if r.read(1) != 0 {
		sx, sy := uint64(1), uint64(1)
		if chroma == 1 || chroma == 2 {
			sx = 2
		}
		if chroma == 1 {
			sy = 2
		}
		horizontal := sx * (uint64(r.ue()) + uint64(r.ue()))
		vertical := sy * (uint64(r.ue()) + uint64(r.ue()))
		if r.err == nil && (horizontal >= uint64(width) || vertical >= uint64(height)) {
			return Sequence{}, errors.New("invalid HEVC conformance window")
		}
		width -= uint32(horizontal)
		height -= uint32(vertical)
	}
	lumaDepth, chromaDepth := r.ue(), r.ue()
	if r.err != nil {
		return Sequence{}, r.err
	}
	if width == 0 || height == 0 || lumaDepth > 8 || chromaDepth > 8 {
		return Sequence{}, errors.New("invalid HEVC dimensions or sample depth")
	}
	return Sequence{width, height, uint8(chroma), uint8(lumaDepth + 8), uint8(chromaDepth + 8), separate}, nil
}
