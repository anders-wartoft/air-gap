package tcpack

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

type receipt struct {
	conn   net.Conn
	done   chan struct{}
	err    error
	refs   int
	timer  *time.Timer
	credit chan struct{}
}

type Client struct {
	mu       sync.Mutex
	settings Settings
	conn     net.Conn
	slots    chan struct{}
	pending  map[string]*receipt
	closed   bool
}

func NewClient(s Settings) (*Client, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if !s.Enabled() {
		return nil, fmt.Errorf("TCP ACK client requires an enabled ACK mode")
	}
	return &Client{settings: s, pending: make(map[string]*receipt)}, nil
}

func (c *Client) Attach(conn net.Conn, window ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil && c.conn != conn {
		c.failLocked(c.conn, errors.New("TCP ACK connection replaced"))
	}
	size := c.settings.MaxInFlight
	if len(window) > 0 {
		size = min(size, window[0])
	}
	c.conn, c.slots = conn, make(chan struct{}, size)
}

func (c *Client) Track(ctx context.Context, conn net.Conn, id string) (bool, error) {
	c.mu.Lock()
	if c.closed || c.conn != conn {
		c.mu.Unlock()
		return false, errors.New("TCP ACK connection unavailable")
	}
	if r := c.pending[id]; r != nil {
		r.refs++
		c.mu.Unlock()
		return false, nil
	}
	slots := c.slots
	c.mu.Unlock()
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.conn != conn {
		<-slots
		return false, errors.New("TCP ACK connection changed during admission")
	}
	if r := c.pending[id]; r != nil {
		r.refs++
		<-slots
		return false, nil
	}
	r := &receipt{conn: conn, done: make(chan struct{}), refs: 1, credit: slots}
	c.pending[id] = r
	r.timer = time.AfterFunc(c.settings.Timeout(), func() {
		c.expire(id, r)
	})
	return true, nil
}

func (c *Client) expire(id string, r *receipt) {
	c.mu.Lock()
	if c.pending[id] != r {
		c.mu.Unlock()
		return
	}
	select {
	case <-r.done:
		c.mu.Unlock()
		return
	default:
	}
	c.failLocked(r.conn, fmt.Errorf("TCP ACK deadline exceeded: %w", context.DeadlineExceeded))
	if c.conn == r.conn {
		c.conn = nil
	}
	c.mu.Unlock()
	CloseSocket(r.conn)
}

func (c *Client) finishLocked(r *receipt, err error) {
	select {
	case <-r.done:
		return
	default:
	}
	r.err = err
	if r.timer != nil {
		r.timer.Stop()
	}
	if r.credit != nil {
		<-r.credit
		r.credit = nil
	}
	close(r.done)
}

func (c *Client) failLocked(conn net.Conn, err error) {
	for _, r := range c.pending {
		if r.conn == conn {
			c.finishLocked(r, err)
		}
	}
}

func (c *Client) Fail(conn net.Conn, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failLocked(conn, err)
	if c.conn == conn {
		c.conn = nil
	}
}

func (c *Client) Receive(conn net.Conn, m Message) error {
	if err := m.validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if m.Kind == "error" {
		err := fmt.Errorf("downstream Kafka did not confirm delivery: %s", m.Error)
		c.failLocked(conn, err)
		return err
	}
	if m.Kind != "ack" {
		return fmt.Errorf("unexpected TCP ACK message %q", m.Kind)
	}
	for _, id := range m.IDs {
		if r := c.pending[id]; r != nil && r.conn == conn {
			c.finishLocked(r, nil)
		}
	}
	return nil
}

func (c *Client) releaseLocked(id string, r *receipt) {
	r.refs--
	if r.refs == 0 && c.pending[id] == r {
		delete(c.pending, id)
		if r.timer != nil {
			r.timer.Stop()
		}
		if r.credit != nil {
			<-r.credit
			r.credit = nil
		}
	}
}

func (c *Client) Wait(ctx context.Context, id string) error {
	c.mu.Lock()
	r := c.pending[id]
	c.mu.Unlock()
	if r == nil {
		return fmt.Errorf("missing TCP ACK receipt for %q", id)
	}
	defer func() {
		c.mu.Lock()
		c.releaseLocked(id, r)
		c.mu.Unlock()
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) Abandon(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.pending[id]; r != nil {
		c.releaseLocked(id, r)
	}
}

func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for _, r := range c.pending {
		c.finishLocked(r, errors.New("TCP ACK client closed"))
	}
}

func CloseSocket(conn net.Conn) error {
	if tlsConn, ok := conn.(*tls.Conn); ok {
		return tlsConn.NetConn().Close()
	}
	return conn.Close()
}
