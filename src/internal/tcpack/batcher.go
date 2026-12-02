package tcpack

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"
)

type result struct {
	id  string
	err error
}

type Batcher struct {
	ctx       context.Context
	cancel    context.CancelFunc
	conn      net.Conn
	settings  Settings
	results   chan result
	done      chan struct{}
	written   func([]string)
	failed    func(error)
	closeOnce sync.Once
}

func NewBatcher(conn net.Conn, settings Settings, written func([]string), failed func(error)) *Batcher {
	ctx, cancel := context.WithCancel(context.Background())
	b := &Batcher{ctx: ctx, cancel: cancel, conn: conn, settings: settings,
		results: make(chan result, settings.MaxInFlight), done: make(chan struct{}), written: written, failed: failed}
	go b.run()
	return b
}

// Producer promises must never wait for a network write.
func (b *Batcher) Complete(id string, err error) error {
	if b.ctx.Err() != nil {
		return b.ctx.Err()
	}
	select {
	case b.results <- result{id, err}:
		return nil
	default:
		return fmt.Errorf("TCP ACK result queue exceeded the in-flight limit")
	}
}

func (b *Batcher) run() {
	defer close(b.done)
	ticker := time.NewTicker(time.Duration(b.settings.FlushIntervalMs) * time.Millisecond)
	defer ticker.Stop()
	var ids []string
	flush := func() error {
		for len(ids) > 0 {
			count := min(MaxIDs, len(ids))
			batch := ids[:count]
			if err := Write(b.conn, Message{Version: Version, Kind: "ack", IDs: batch}, b.settings.Timeout()); err != nil {
				return err
			}
			b.written(batch)
			ids = ids[count:]
		}
		ids = nil
		return nil
	}
	fail := func(err error) {
		b.cancel()
		CloseSocket(b.conn)
		b.failed(err)
	}
	for {
		select {
		case <-b.ctx.Done():
			return
		case r := <-b.results:
			if r.err != nil {
				if err := flush(); err != nil {
					fail(err)
					return
				}
				err := Write(b.conn, Message{Version: Version, Kind: "error", IDs: []string{r.id},
					Error: "Kafka did not confirm production"}, b.settings.Timeout())
				if err == nil {
					err = fmt.Errorf("Kafka production failed: %w", r.err)
				}
				fail(err)
				return
			}
			ids = append(ids, r.id)
			if len(ids) >= b.settings.BatchSize() {
				if err := flush(); err != nil {
					fail(err)
					return
				}
			}
		case <-ticker.C:
			if err := flush(); err != nil {
				fail(err)
				return
			}
		}
	}
}

func (b *Batcher) Close() {
	b.closeOnce.Do(func() {
		b.cancel()
		CloseSocket(b.conn)
		<-b.done
	})
}
