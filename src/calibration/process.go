package calibration

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// LogLine is one log record of a trial process.
type LogLine struct {
	Severity string
	Body     string
}

type otlpLine struct {
	ResourceLogs []struct {
		ScopeLogs []struct {
			LogRecords []struct {
				SeverityText string `json:"severityText"`
				Body         struct {
					StringValue string `json:"stringValue"`
				} `json:"body"`
			} `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

// ParseLogLine extracts the severity and message of an OTLP/JSON or text log line.
// Other lines are returned as their text.
func ParseLogLine(line string) LogLine {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "{") {
		var l otlpLine
		if json.Unmarshal([]byte(line), &l) == nil {
			for _, rl := range l.ResourceLogs {
				for _, sl := range rl.ScopeLogs {
					for _, r := range sl.LogRecords {
						return LogLine{Severity: strings.ToUpper(r.SeverityText), Body: strings.TrimSpace(r.Body.StringValue)}
					}
				}
			}
		}
	}
	text := line
	if len(text) > 20 {
		if _, err := time.Parse("2006/01/02 15:04:05", text[:19]); err == nil && text[19] == ' ' {
			text = text[20:]
		}
	}
	for _, severity := range []string{"DEBUG", "INFO", "WARN", "WARNING", "ERROR", "FATAL", "PANIC"} {
		if body, ok := strings.CutPrefix(text, "["+severity+"] "); ok {
			return LogLine{Severity: severity, Body: strings.TrimSpace(body)}
		}
	}
	return LogLine{Body: line}
}

const processTail = 20

// Process is a trial process: the same executable started with a temporary
// configuration. Its output is parsed line by line.
type Process struct {
	cmd    *exec.Cmd
	done   chan struct{}
	err    error
	config string

	mu       sync.Mutex
	problems []string
	stopping bool
}

// StartProcess runs path with args and env. onLine is called for each
// output line from a single goroutine. config is a temporary file removed
// when the process exits.
func StartProcess(path string, args, env []string, config string, onLine func(LogLine)) (*Process, error) {
	cmd := exec.Command(path, args...)
	cmd.Env = env
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	w.Close()
	p := &Process{cmd: cmd, done: make(chan struct{}), config: config}
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		p.scan(r, onLine)
	}()
	go func() {
		err := cmd.Wait()
		<-scanned
		r.Close()
		if config != "" {
			os.Remove(config)
		}
		p.mu.Lock()
		p.err = err
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

func (p *Process) scan(r io.Reader, onLine func(LogLine)) {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for s.Scan() {
		l := ParseLogLine(s.Text())
		if l.Body == "" {
			continue
		}
		switch l.Severity {
		case "WARN", "WARNING", "ERROR", "FATAL", "PANIC":
			p.mu.Lock()
			p.problems = append(p.problems, l.Body)
			if len(p.problems) > processTail {
				p.problems = p.problems[1:]
			}
			p.mu.Unlock()
		}
		if onLine != nil {
			onLine(l)
		}
	}
	// Drain anything left after a scanner error so the child never blocks.
	io.Copy(io.Discard, r)
}

// Done is closed when the process has exited.
func (p *Process) Done() <-chan struct{} { return p.done }

// Problems returns the most recent warning and error messages, newest first.
func (p *Process) Problems() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.problems))
	for i := len(p.problems) - 1; i >= 0; i-- {
		out = append(out, p.problems[i])
	}
	return out
}

// ExitError reports an unexpected exit, with the latest problem logged.
func (p *Process) ExitError() error {
	select {
	case <-p.done:
	default:
		return nil
	}
	p.mu.Lock()
	err, stopping := p.err, p.stopping
	p.mu.Unlock()
	if stopping {
		return nil
	}
	msg := fmt.Sprintf("trial process exited (%v)", err)
	if err == nil {
		msg = "trial process exited"
	}
	if problems := p.Problems(); len(problems) > 0 {
		msg += ": " + problems[0]
	}
	return errors.New(msg)
}

// Stop terminates the process, waiting up to timeout before killing it.
func (p *Process) Stop(timeout time.Duration) {
	p.mu.Lock()
	p.stopping = true
	p.mu.Unlock()
	select {
	case <-p.done:
		return
	default:
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(timeout):
		p.cmd.Process.Kill()
		<-p.done
	}
}
