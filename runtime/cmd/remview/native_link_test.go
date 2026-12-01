package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestNativeLinkChunksAndReassemblesStream(t *testing.T) {
	var records [][]byte
	writer := newNativeLink(context.Background(), 3, func(chunk []byte) error {
		records = append(records, bytes.Clone(chunk))
		return nil
	})
	if n, err := writer.Write([]byte("controller record")); n != 17 || err != nil {
		t.Fatalf("write = %d, %v", n, err)
	}
	reader := newNativeLink(context.Background(), 3, nil)
	for _, chunk := range records {
		if len(chunk) > 3 || !reader.deliver(chunk) {
			t.Fatalf("unexpected chunk %q", chunk)
		}
	}
	actual := make([]byte, 17)
	if _, err := io.ReadFull(reader, actual); err != nil || string(actual) != "controller record" {
		t.Fatalf("read = %q, %v", actual, err)
	}
	reader.Close()
	if _, err := reader.Read(actual); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("read after close returned %v", err)
	}
}

func TestNativeLinkClosesWhenItsBoundedQueueOverflows(t *testing.T) {
	link := newNativeLink(context.Background(), 8, nil)
	for i := 0; i < cap(link.incoming); i++ {
		if !link.deliver([]byte{1}) {
			t.Fatalf("chunk %d unexpectedly rejected", i)
		}
	}
	if link.deliver([]byte{2}) {
		t.Fatal("unbounded queue")
	}
	if _, err := link.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("read after overload returned %v", err)
	}
}
