package calibration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"sitia.nu/airgap/src/internal/calibrationmeta"
)

// ClientConfig configures the upstream side of the control connection.
type ClientConfig struct {
	Session          string
	Options          Options
	ConnectTimeout   time.Duration
	ReconnectTimeout time.Duration
	Log              func(format string, args ...any)
}

// Client is the calibration coordinator's connection to the helper. It
// reconnects with the same session when the connection is lost.
type Client struct {
	addr string
	cfg  ClientConfig

	mu        sync.Mutex
	opts      Options
	conn      net.Conn
	reader    *bufio.Reader
	abandoned bool
	machine   calibrationmeta.Metadata
}

const anotherClient = "another calibration client"

// Connect waits up to cfg.ConnectTimeout for the helper at addr and merges
// both sides' options.
func Connect(ctx context.Context, addr string, cfg ClientConfig) (*Client, error) {
	c := &Client{addr: addr, cfg: cfg, opts: cfg.Options}
	if err := c.dial(ctx, cfg.ConnectTimeout); err != nil {
		return nil, err
	}
	return c, nil
}

// Options returns the options merged with the helper's.
func (c *Client) Options() Options {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts.clone()
}

// Machine returns the downstream helper's reported machine information.
func (c *Client) Machine() calibrationmeta.Metadata {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.machine.Clone()
}

// dial connects and says hello, retrying until timeout. Errors reported by
// the helper other than a busy helper are returned immediately.
func (c *Client) dial(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for {
		err := c.hello(ctx, deadline)
		if err == nil {
			if c.cfg.Log != nil {
				c.cfg.Log("Connected to calibration helper at %s", c.addr)
			}
			return nil
		}
		var remote *RemoteError
		if errors.As(err, &remote) && !strings.Contains(remote.Message, anotherClient) {
			return err
		}
		last = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			return fmt.Errorf("calibration helper at %s was not reachable within %s: %v", c.addr, timeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(wait, 200*time.Millisecond)):
		}
	}
}

func (c *Client) hello(ctx context.Context, deadline time.Time) error {
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return err
	}
	reader := bufio.NewReaderSize(conn, 64*1024)
	conn.SetDeadline(deadline)
	resp, err := exchange(conn, reader, Request{Op: "hello", Protocol: ProtocolVersion, Session: c.cfg.Session,
		Options: c.cfg.Options.Shared()})
	if err == nil && !resp.OK {
		err = &RemoteError{Message: resp.Error}
	}
	var merged Options
	if err == nil {
		merged, err = MergeOptions(c.cfg.Options, resp.Options)
	}
	if err != nil {
		conn.Close()
		return err
	}
	conn.SetDeadline(time.Time{})
	c.conn, c.reader, c.opts = conn, reader, merged
	c.machine = resp.Machine.Clone()
	return nil
}

func exchange(conn net.Conn, reader *bufio.Reader, req Request) (Response, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return Response{}, err
	}
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return Response{}, err
	}
	var resp Response
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.UseNumber()
	if err := decoder.Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("invalid calibration helper response: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Response{}, errors.New("invalid calibration helper response: unexpected data after JSON")
	}
	return resp, nil
}

// call sends one request, reconnecting and resending it when the
// connection fails. Every operation is safe to repeat.
func (c *Client) call(ctx context.Context, req Request) (Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if c.abandoned {
			return Response{}, errors.New("calibration client closed")
		}
		if c.conn == nil {
			if c.cfg.Log != nil {
				c.cfg.Log("Control connection to the calibration helper lost; reconnecting for up to %s", c.cfg.ReconnectTimeout)
			}
			if err := c.dial(ctx, c.cfg.ReconnectTimeout); err != nil {
				return Response{}, err
			}
		}
		conn := c.conn
		stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
		resp, err := exchange(conn, c.reader, req)
		stop()
		if err == nil {
			if resp.Lost {
				return resp, ErrTrialLost
			}
			if !resp.OK {
				return resp, &RemoteError{Message: resp.Error}
			}
			return resp, nil
		}
		conn.Close()
		c.conn = nil
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
	}
}

// StartTrial starts a downstream trial and returns its destination.
func (c *Client) StartTrial(ctx context.Context, spec TrialSpec) (string, error) {
	info, err := c.StartTrialInfo(ctx, spec)
	return info.Destination, err
}

// StartTrialInfo starts a downstream trial and describes its destination.
func (c *Client) StartTrialInfo(ctx context.Context, spec TrialSpec) (TrialInfo, error) {
	resp, err := c.call(ctx, Request{Op: "start", Trial: &spec})
	return TrialInfo{Destination: resp.Destination, Partitions: resp.Partitions}, err
}

func countOf(resp Response, err error) (Count, error) {
	if err != nil {
		return Count{}, err
	}
	if resp.Count == nil {
		return Count{}, errors.New("calibration helper response without a count")
	}
	return *resp.Count, nil
}

// TrialCount reports a running trial's verified record count.
func (c *Client) TrialCount(ctx context.Context, id string) (Count, error) {
	return countOf(c.call(ctx, Request{Op: "count", ID: id}))
}

// StopTrial stops a trial and returns its final count.
func (c *Client) StopTrial(ctx context.Context, id string) (Count, error) {
	return countOf(c.call(ctx, Request{Op: "stop", ID: id}))
}

// Finish stops the helper.
func (c *Client) Finish(ctx context.Context) error {
	_, err := c.call(ctx, Request{Op: "finish"})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	c.abandoned = true
	return err
}

// dropConnection simulates a lost control connection.
func (c *Client) dropConnection() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		c.conn.Close()
	}
}

// abandon closes the connection without reconnecting.
func (c *Client) abandon() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	c.abandoned = true
}
