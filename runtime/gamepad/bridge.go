package gamepad

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

const (
	KeepaliveInterval = 100 * time.Millisecond
	AttachmentTimeout = 250 * time.Millisecond
	maxQueuedRecords  = 32
	maxControlAge     = 5 * time.Second
	reportIOError     = 5 // The UHID ABI treats any nonzero status as EIO.
)

var ErrAttachmentTimeout = errors.New("native controller attachment timed out")

// PhysicalDevice exposes reports from the viewer's selected device. ReadInput
// runs independently of feedback operations. Close interrupts outstanding I/O.
type PhysicalDevice interface {
	Info() DeviceInfo
	ReadInput() ([]byte, error)
	WriteOutput(ReportType, []byte) error
	GetReport(ReportType, byte) ([]byte, error)
	SetReport(ReportType, byte, []byte) error
	io.Closer
}

// VirtualDevice exposes one host-side attachment. ReadFeedback runs
// independently of input and reply writes. Close removes the attachment.
type VirtualDevice interface {
	ReadFeedback() (Record, error)
	WriteInput([]byte) error
	Reply(Record) error
	io.Closer
}

// VirtualOpener may enforce a locally configured controller profile before
// creating the host-side device for a peer's descriptor.
type VirtualOpener func(DeviceInfo) (VirtualDevice, error)

// RunViewer streams the selected physical controller until it detaches or the
// session closes. It owns the device and the link.
func RunViewer(ctx context.Context, link RecordConn, device PhysicalDevice) error {
	a, dispose := setupAttachment(ctx, link)
	defer dispose()
	if err := a.write(Record{Kind: RecordAttach, Device: device.Info()}); err != nil {
		dispose()
		device.Close()
		return attachmentError(ctx, err)
	}
	return a.run(ctx, device, viewerInbound, func() error {
		data, err := device.ReadInput()
		if err != nil {
			return fmt.Errorf("reading physical input: %w", err)
		}
		return a.write(Record{Kind: RecordInput, Data: data})
	}, func(record Record) error {
		switch record.Kind {
		case RecordOutput:
			if err := device.WriteOutput(record.ReportType, record.Data); err != nil {
				return fmt.Errorf("writing physical output: %w", err)
			}
			return nil
		case RecordGetReport:
			data, err := device.GetReport(record.ReportType, record.Number)
			r := Record{Kind: RecordGetReportReply, ID: record.ID, Data: data}
			if err != nil {
				r.Status, r.Data = reportIOError, nil
			}
			return a.write(r)
		case RecordSetReport:
			r := Record{Kind: RecordSetReportReply, ID: record.ID}
			if err := device.SetReport(record.ReportType, record.Number, record.Data); err != nil {
				r.Status = reportIOError
			}
			return a.write(r)
		}
		return ErrInvalidRecord
	})
}

// RunHost creates one host-side virtual controller from the first record. The
// caller must supply a stream dedicated to an authorized controller attachment.
func RunHost(ctx context.Context, link RecordConn, open VirtualOpener) error {
	a, dispose := setupAttachment(ctx, link)
	defer dispose()
	start, err := link.ReadRecord()
	if err != nil {
		return attachmentError(ctx, err)
	}
	if start.Kind != RecordAttach {
		return fmt.Errorf("%w: expected an attachment", ErrInvalidRecord)
	}
	if err := start.validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	device, err := open(start.Device)
	if err != nil {
		return fmt.Errorf("creating virtual controller: %w", err)
	}

	pending := reportRequests{m: make(map[uint32]pendingReport)}
	return a.run(ctx, device, hostInbound, func() error {
		record, err := device.ReadFeedback()
		if err != nil {
			return fmt.Errorf("reading virtual feedback: %w", err)
		}
		switch record.Kind {
		case RecordOutput:
		case RecordGetReport, RecordSetReport:
			if err := pending.add(record); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: unexpected virtual feedback %d", ErrInvalidRecord, record.Kind)
		}
		return a.write(record)
	}, func(record Record) error {
		if record.Kind == RecordInput {
			if err := device.WriteInput(record.Data); err != nil {
				return fmt.Errorf("writing virtual input: %w", err)
			}
			return nil
		}
		if err := pending.finish(record); err != nil {
			return err
		}
		if err := device.Reply(record); err != nil {
			return fmt.Errorf("completing virtual report: %w", err)
		}
		return nil
	})
}

func viewerInbound(kind Kind) bool {
	return kind == RecordOutput || kind == RecordGetReport || kind == RecordSetReport
}

func hostInbound(kind Kind) bool {
	return kind == RecordInput || kind == RecordGetReportReply || kind == RecordSetReportReply
}

type pendingReport struct {
	kind    Kind
	expires time.Time
}

type reportRequests struct {
	mu sync.Mutex
	m  map[uint32]pendingReport
}

func (p *reportRequests) add(r Record) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for id, request := range p.m {
		if !request.expires.After(now) {
			delete(p.m, id)
		}
	}
	if _, duplicate := p.m[r.ID]; duplicate || len(p.m) == maxQueuedRecords {
		return fmt.Errorf("%w: too many or duplicate virtual report requests", ErrInvalidRecord)
	}
	kind := RecordGetReportReply
	if r.Kind == RecordSetReport {
		kind = RecordSetReportReply
	}
	p.m[r.ID] = pendingReport{kind: kind, expires: now.Add(maxControlAge)}
	return nil
}

func (p *reportRequests) finish(r Record) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	request, found := p.m[r.ID]
	if !found || request.kind != r.Kind || !request.expires.After(time.Now()) {
		return fmt.Errorf("%w: unexpected reply to report %d", ErrInvalidRecord, r.ID)
	}
	delete(p.m, r.ID)
	return nil
}

type attachment struct {
	link      RecordConn
	closeLink func()
	writeMu   sync.Mutex
}

func setupAttachment(ctx context.Context, link RecordConn) (*attachment, func()) {
	closeLink := sync.OnceFunc(func() { link.Close() })
	stop := context.AfterFunc(ctx, closeLink)
	cleanup := func() {
		stop()
		closeLink()
	}
	return &attachment{link: link, closeLink: closeLink}, cleanup
}

func (a *attachment) write(r Record) error {
	if err := r.validate(); err != nil {
		return err
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	if err := a.link.WriteRecord(r); err != nil {
		return fmt.Errorf("sending controller record: %w", err)
	}
	return nil
}

func (a *attachment) run(ctx context.Context, device io.Closer, accept func(Kind) bool, produce func() error, consume func(Record) error) error {
	ctx, cancel := context.WithCancel(ctx)
	incoming := make(chan Record, maxQueuedRecords)
	ended := make(chan error, 4)
	var lastReceive atomic.Int64
	start := time.Now()
	var workers sync.WaitGroup
	worker := func(fn func() error) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			ended <- fn()
		}()
	}
	worker(func() error {
		for {
			r, err := a.link.ReadRecord()
			if err != nil {
				return err
			}
			if err := r.validate(); err != nil {
				return err
			}
			if r.Kind != RecordKeepalive && !accept(r.Kind) {
				return fmt.Errorf("%w: unexpected controller record %d", ErrInvalidRecord, r.Kind)
			}
			lastReceive.Store(int64(time.Since(start)))
			if r.Kind == RecordKeepalive {
				continue
			}
			select {
			case incoming <- r:
			default:
				return errors.New("native controller input or feedback queue is full")
			}
		}
	})
	worker(func() error {
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case r := <-incoming:
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := consume(r); err != nil {
					return err
				}
			}
		}
	})
	worker(func() error {
		for ctx.Err() == nil {
			if err := produce(); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	worker(func() error {
		ticker := time.NewTicker(KeepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				if err := a.write(Record{Kind: RecordKeepalive}); err != nil {
					return err
				}
			}
		}
	})

	var err error
	delay := AttachmentTimeout
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for err == nil {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case err = <-ended:
		case <-timer.C:
			delay = AttachmentTimeout - (time.Since(start) - time.Duration(lastReceive.Load()))
			if delay <= 0 {
				err = ErrAttachmentTimeout
			} else {
				timer.Reset(delay)
			}
		}
	}
	result := attachmentError(ctx, err)
	cancel()
	a.closeLink()
	closeErr := device.Close()
	workers.Wait()
	if result == nil && closeErr != nil {
		result = fmt.Errorf("closing controller: %w", closeErr)
	}
	return result
}

func attachmentError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
