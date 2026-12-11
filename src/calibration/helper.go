package calibration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"sitia.nu/airgap/src/internal/calibrationmeta"
)

// HelperConfig configures the downstream calibration helper.
type HelperConfig struct {
	Options            Options
	FirstClientTimeout time.Duration
	ReconnectTimeout   time.Duration
	Launcher           Launcher
	Log                func(format string, args ...any)
	Machine            calibrationmeta.Metadata
}

type helperTrial struct {
	id      string
	running RunningTrial
	final   *Count
}

type helper struct {
	cfg  HelperConfig
	ctx  context.Context
	mu   sync.Mutex
	opts Options
	// session identifies the calibration run that owns trial.
	session string
	trial   *helperTrial

	finished     chan struct{}
	finishOnce   sync.Once
	fatal        chan error
	disconnected chan net.Conn
	done         chan struct{}
}

func (h *helper) logf(format string, args ...any) {
	if h.cfg.Log != nil {
		h.cfg.Log(format, args...)
	}
}

// ServeHelper runs the calibration helper on ln until the client finishes,
// no client connects in time, or the client does not reconnect in time.
// Only one client is served at a time.
func ServeHelper(ctx context.Context, ln net.Listener, cfg HelperConfig) error {
	h := &helper{cfg: cfg, ctx: ctx, opts: cfg.Options, finished: make(chan struct{}),
		fatal: make(chan error, 1), disconnected: make(chan net.Conn, 1), done: make(chan struct{})}
	defer close(h.done)
	defer ln.Close()
	defer h.stopTrial(true)

	conns := make(chan net.Conn)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				close(conns)
				return
			}
			select {
			case conns <- c:
			case <-ctx.Done():
				c.Close()
			}
		}
	}()

	var active net.Conn
	defer func() {
		if active != nil {
			active.Close()
		}
	}()
	timer := time.NewTimer(cfg.FirstClientTimeout)
	defer timer.Stop()
	timeout := func() error {
		return fmt.Errorf("no calibration client connected within %s", cfg.FirstClientTimeout)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-h.fatal:
			return err
		case <-h.finished:
			return nil
		case c, ok := <-conns:
			if !ok {
				return errors.New("calibration helper listener closed")
			}
			if active != nil {
				go rejectClient(c)
				continue
			}
			active = c
			timer.Stop()
			go h.serve(c)
		case c := <-h.disconnected:
			if c != active {
				continue
			}
			active = nil
			select {
			case <-h.finished:
				return nil
			case err := <-h.fatal:
				return err
			default:
			}
			h.logf("Calibration client disconnected; waiting up to %s for it to reconnect", cfg.ReconnectTimeout)
			timer.Reset(cfg.ReconnectTimeout)
			timeout = func() error {
				return fmt.Errorf("calibration client did not reconnect within %s; the trial was stopped", cfg.ReconnectTimeout)
			}
		case <-timer.C:
			return timeout()
		}
	}
}

func rejectClient(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	writeResponse(c, Response{Error: "another calibration client is active"})
}

func writeResponse(c net.Conn, resp Response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	_, err = c.Write(append(data, '\n'))
	return err
}

func (h *helper) serve(c net.Conn) {
	defer func() {
		c.Close()
		select {
		case h.disconnected <- c:
		case <-h.done:
		}
	}()
	reader := bufio.NewReaderSize(c, 64*1024)
	hello := false
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			writeResponse(c, Response{Error: "invalid calibration request"})
			return
		}
		if !hello && req.Op != "hello" {
			writeResponse(c, Response{Error: "the first calibration request must be hello"})
			return
		}
		resp, after, done := h.handle(req)
		if req.Op == "hello" && resp.OK {
			hello = true
		}
		err = writeResponse(c, resp)
		// Signal the main loop only after the reply is written, because it
		// closes the connection when it returns.
		if after != nil {
			after()
		}
		if err != nil || done {
			return
		}
	}
}

func (h *helper) handle(req Request) (Response, func(), bool) {
	switch req.Op {
	case "hello":
		if req.Protocol != ProtocolVersion {
			return Response{Error: fmt.Sprintf("unsupported calibration protocol %d, want %d", req.Protocol, ProtocolVersion)}, nil, true
		}
		if req.Session == "" {
			return Response{Error: "missing calibration session"}, nil, true
		}
		merged, err := MergeOptions(h.cfg.Options, req.Options)
		if err != nil {
			return Response{Error: err.Error()}, func() { h.fail(err) }, true
		}
		h.mu.Lock()
		if h.session != req.Session {
			if h.session != "" {
				h.logf("New calibration session; discarding the previous session's trial")
			}
			h.session = req.Session
			h.mu.Unlock()
			h.stopTrial(true)
			h.mu.Lock()
		}
		h.opts = merged
		h.mu.Unlock()
		return Response{OK: true, Options: h.cfg.Options.Shared(), Machine: h.cfg.Machine}, nil, false
	case "start":
		if req.Trial == nil {
			return Response{Error: "missing trial"}, nil, false
		}
		h.mu.Lock()
		opts := h.opts
		h.mu.Unlock()
		if err := checkTrialSpec(*req.Trial, opts); err != nil {
			return Response{Error: err.Error()}, nil, false
		}
		h.stopTrial(true)
		if req.Trial.Timing != nil {
			h.logf("Starting calibration trial %s (~%d%% done, %s) with %v", req.Trial.ID, req.Trial.Progress, *req.Trial.Timing, req.Trial.Settings)
		} else if p := req.Trial.Progress; p > 0 && p < 100 {
			h.logf("Starting calibration trial %s (~%d%% done) with %v", req.Trial.ID, p, req.Trial.Settings)
		} else {
			h.logf("Starting calibration trial %s with %v", req.Trial.ID, req.Trial.Settings)
		}
		running, err := h.cfg.Launcher.Start(h.ctx, *req.Trial, opts)
		if err != nil {
			return Response{Error: err.Error()}, nil, false
		}
		h.mu.Lock()
		h.trial = &helperTrial{id: req.Trial.ID, running: running}
		h.mu.Unlock()
		resp := Response{OK: true, Destination: running.Destination()}
		if pt, ok := running.(PartitionedTrial); ok {
			resp.Partitions = pt.Partitions()
		}
		return resp, nil, false
	case "count", "stop":
		h.mu.Lock()
		t := h.trial
		h.mu.Unlock()
		if t == nil || t.id != req.ID {
			return Response{Lost: true, Error: ErrTrialLost.Error()}, nil, false
		}
		if t.final != nil {
			c := *t.final
			return Response{OK: true, Count: &c}, nil, false
		}
		var n Count
		var err error
		if req.Op == "stop" {
			n, err = h.stopTrial(false)
		} else {
			n, err = t.running.Count()
		}
		if err != nil {
			return Response{Error: err.Error()}, nil, false
		}
		return Response{OK: true, Count: &n}, nil, false
	case "finish":
		h.stopTrial(true)
		return Response{OK: true}, func() { h.finishOnce.Do(func() { close(h.finished) }) }, true
	default:
		return Response{Error: fmt.Sprintf("unsupported calibration operation %q", req.Op)}, nil, false
	}
}

func (h *helper) fail(err error) {
	select {
	case h.fatal <- err:
	default:
	}
}

// stopTrial stops the running trial and keeps its final count, or discards
// the trial entirely.
func (h *helper) stopTrial(discard bool) (Count, error) {
	h.mu.Lock()
	t := h.trial
	if discard {
		h.trial = nil
	}
	h.mu.Unlock()
	if t == nil {
		return Count{}, nil
	}
	if t.final != nil {
		return *t.final, nil
	}
	n, err := t.running.Stop()
	if err != nil {
		return n, err
	}
	if !discard {
		h.mu.Lock()
		t.final = &n
		h.mu.Unlock()
	}
	return n, nil
}
