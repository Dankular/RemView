package session

import (
	"net"
	"testing"
	"time"
)

// Discard the serialized record synchronously, isolating framing from DTLS and socket costs.
type benchmarkRecordSink struct{ net.Conn }

func (benchmarkRecordSink) SetWriteDeadline(time.Time) error { return nil }
func (benchmarkRecordSink) Write(data []byte) (int, error)   { return len(data), nil }

func BenchmarkSendVideoFragment(b *testing.B) {
	now := time.Now()
	t := newTransport(&Session{conn: benchmarkRecordSink{}}, Options{Role: Host, MaxBitrate: 12000000}, now)
	data := make([]byte, videoChunk)
	work := &outFrame{deadline: now.Add(frameLifetime)}
	t.video = []*outFrame{work}
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		work.frame.Data, work.offset, work.ackDeadline = data, 0, time.Time{}
		t.credit, t.stats.InFlightBytes = maxRecord*2, 0
		item := t.nextVideo(now)
		if err := t.transmit(item.kind, item.payload, item, now); err != nil {
			b.Fatal(err)
		}
		delete(t.sent, t.packetNo)
	}
}
