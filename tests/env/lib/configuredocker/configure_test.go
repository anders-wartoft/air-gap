// Package configuredocker is TC-61: airgap-configure answers prompts by id,
// writes generation-numbered files, reloads them as defaults, and the real
// upstream (properties file) and downstream (env file only) carry Kafka events
// over loopback UDP using that output. It runs inside the TC-61 container.
package configuredocker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"sitia.nu/airgap/src/configure"
)

var promptLine = regexp.MustCompile(`^(\S+) \[(.*)\]: $`)

type run struct {
	prompts  map[string]string // id -> offered default
	output   string
	exitCode int
}

// configureRun runs airgap-configure on dir and answers each prompt from
// answers by id; other prompts get Enter.
func configureRun(t *testing.T, dir string, answers map[string]string, flags ...string) run {
	t.Helper()
	cmd := exec.Command(filepath.Join(os.Getenv("AIRGAP_TEST_BIN_DIR"), "airgap-configure"), append(flags, dir)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := run{prompts: map[string]string{}}
	var transcript, line strings.Builder
	seen := map[string]int{}
	reader := bufio.NewReader(stdout)
	timer := time.AfterFunc(60*time.Second, func() { cmd.Process.Kill() })
	defer timer.Stop()
	for {
		b, err := reader.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		transcript.WriteByte(b)
		if b == '\n' {
			line.Reset()
			continue
		}
		line.WriteByte(b)
		m := promptLine.FindStringSubmatch(line.String())
		if m == nil {
			continue
		}
		id := m[1]
		seen[id]++
		if seen[id] > 3 {
			cmd.Process.Kill()
			t.Fatalf("prompt %s repeated; transcript:\n%s", id, transcript.String())
		}
		if _, ok := r.prompts[id]; !ok {
			r.prompts[id] = m[2]
		}
		fmt.Fprintln(stdin, answers[id])
		line.Reset()
	}
	stdin.Close()
	err = cmd.Wait()
	r.output = transcript.String() + stderr.String()
	if exit, ok := err.(*exec.ExitError); ok {
		r.exitCode = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return r
}

var components = []string{"upstream", "downstream", "resend", "create", "dedup"}

// files lists the generated files of one generation; dedup has no
// properties file.
func files(gen int) []string {
	var names []string
	for _, c := range components {
		names = append(names, fmt.Sprintf("%s-%d.env", c, gen))
		if c != "dedup" {
			names = append(names, fmt.Sprintf("%s-%d.properties", c, gen))
		}
	}
	return names
}

func checkGeneration(t *testing.T, dir string, gen int) {
	t.Helper()
	for _, name := range files(gen) {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("generation %d: %v", gen, err)
		}
		if mode := info.Mode().Perm(); mode != 0600 {
			t.Errorf("%s has mode %o, want 600", name, mode)
		}
	}
}

func readActive(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	parse := configure.ParseProperties
	if strings.HasSuffix(path, ".env") {
		parse = configure.ParseEnv
	}
	entries, _, err := parse(data)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	m := map[string]string{}
	for _, e := range entries {
		m[e.Name] = e.Value
	}
	return m
}

type process struct {
	done chan struct{}
	log  string
}

func start(t *testing.T, role, config string, env []string) *process {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), role+".log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(os.Getenv("AIRGAP_TEST_BIN_DIR"), role), config)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	p := &process{done: make(chan struct{}), log: logPath}
	go func() {
		cmd.Wait()
		log.Close()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				cmd.Process.Kill()
				<-p.done
			}
		}
		if t.Failed() {
			data, _ := os.ReadFile(p.log)
			t.Logf("%s log:\n%s", role, data)
		}
	})
	return p
}

func (p *process) waitLog(t *testing.T, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(p.log)
		if strings.Contains(string(data), marker) {
			return
		}
		select {
		case <-p.done:
			t.Fatalf("process exited before logging %q", marker)
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatalf("process did not log %q within %s", marker, timeout)
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).Port
}

func createTopics(ctx context.Context, t *testing.T, client *kgo.Client, names ...string) {
	t.Helper()
	req := kmsg.NewPtrCreateTopicsRequest()
	for _, name := range names {
		req.Topics = append(req.Topics, kmsg.CreateTopicsRequestTopic{Topic: name, NumPartitions: 1, ReplicationFactor: 1})
	}
	reply, err := req.RequestWith(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range reply.Topics {
		if topic.ErrorCode != 0 {
			t.Fatalf("create topic %s: code %d", topic.Topic, topic.ErrorCode)
		}
	}
}

func TestConfigureOutputRunsComponents(t *testing.T) {
	broker := os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")
	if broker == "" || os.Getenv("AIRGAP_TEST_BIN_DIR") == "" {
		t.Skip("Docker Kafka broker and Linux binaries are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
	defer cancel()
	client, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	prefix := fmt.Sprintf("tc61-%d", time.Now().UnixNano())
	source, dest := prefix+"-source", prefix+"-received"
	createTopics(ctx, t, client, source, dest)
	port := freeUDPPort(t)
	dir := filepath.Join(t.TempDir(), "config")

	answers := map[string]string{
		"shared.transport":             "udp",
		"shared.targetPort":            fmt.Sprint(port),
		"upstream.id":                  "tc61-upstream",
		"upstream.source":              "kafka",
		"upstream.nic":                 "lo",
		"upstream.targetIP":            "127.0.0.1",
		"upstream.payloadSize":         "1400",
		"upstream.bootstrapServers":    broker,
		"upstream.topic":               source,
		"upstream.groupID":             source,
		"upstream.lostEventDirectory":  t.TempDir(),
		"resend.bootstrapServers":      broker,
		"downstream.id":                "tc61-downstream",
		"downstream.nic":               "lo",
		"downstream.targetIP":          "127.0.0.1",
		"downstream.mtu":               "1500",
		"downstream.bootstrapServers":  broker,
		"downstream.topicTranslations": fmt.Sprintf(`{"%s":"%s"}`, source, dest),
		"create.bootstrapServers":      broker,
		"dedup.BOOTSTRAP_SERVERS":      broker,
		"dedup.RAW_TOPICS":             dest,
	}

	// The directory must already exist.
	if missing := configureRun(t, dir, answers); missing.exitCode == 0 || len(missing.prompts) != 0 {
		t.Fatalf("missing directory: exit %d after %d prompts", missing.exitCode, len(missing.prompts))
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("missing directory was created: %v", err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}

	first := configureRun(t, dir, answers)
	if first.exitCode != 0 {
		t.Fatalf("airgap-configure exited %d:\n%s", first.exitCode, first.output)
	}
	for id := range answers {
		if _, ok := first.prompts[id]; !ok {
			t.Errorf("no prompt for %s", id)
		}
	}
	checkGeneration(t, dir, 1)
	up := readActive(t, filepath.Join(dir, "upstream-1.properties"))
	down := readActive(t, filepath.Join(dir, "downstream-1.env"))
	if up["targetPort"] != fmt.Sprint(port) || down["AIRGAP_DOWNSTREAM_TARGET_PORT"] != fmt.Sprint(port) {
		t.Fatalf("shared targetPort not written to both sides: upstream %q, downstream %q",
			up["targetPort"], down["AIRGAP_DOWNSTREAM_TARGET_PORT"])
	}

	// Generation 2: Enter everywhere offers and keeps every generation-1 value.
	second := configureRun(t, dir, nil)
	if second.exitCode != 0 {
		t.Fatalf("second airgap-configure exited %d:\n%s", second.exitCode, second.output)
	}
	if !strings.Contains(second.output, "generation 2") {
		t.Errorf("second run did not announce generation 2:\n%s", second.output)
	}
	for id, want := range answers {
		if got, ok := second.prompts[id]; !ok || got != want {
			t.Errorf("second run offered %s=%q (prompted %v), want loaded %q", id, got, ok, want)
		}
	}
	checkGeneration(t, dir, 2)
	for _, c := range components {
		for _, ext := range []string{".properties", ".env"} {
			if c == "dedup" && ext == ".properties" {
				continue
			}
			a := readActive(t, filepath.Join(dir, c+"-1"+ext))
			b := readActive(t, filepath.Join(dir, c+"-2"+ext))
			if fmt.Sprint(a) != fmt.Sprint(b) {
				t.Errorf("%s%s changed between generations 1 and 2:\n%v\n%v", c, ext, a, b)
			}
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	// Generation 3 with --minimal: only values that differ from the defaults
	// are written, the next run still offers every value, and the components
	// below run from these files.
	third := configureRun(t, dir, nil, "--minimal")
	if third.exitCode != 0 {
		t.Fatalf("minimal airgap-configure exited %d:\n%s", third.exitCode, third.output)
	}
	checkGeneration(t, dir, 3)
	for _, c := range components {
		for _, ext := range []string{".properties", ".env"} {
			if c == "dedup" && ext == ".properties" {
				continue
			}
			full := readActive(t, filepath.Join(dir, c+"-2"+ext))
			minimal := readActive(t, filepath.Join(dir, c+"-3"+ext))
			if len(minimal) == 0 || len(minimal) >= len(full) {
				t.Errorf("%s-3%s has %d active settings, generation 2 has %d", c, ext, len(minimal), len(full))
			}
			for name, value := range minimal {
				if full[name] != value {
					t.Errorf("%s-3%s: %s=%q, generation 2 has %q", c, ext, name, value, full[name])
				}
			}
		}
	}
	if up := readActive(t, filepath.Join(dir, "upstream-3.properties")); up["logLevel"] != "" || up["topic"] != source {
		t.Errorf("minimal upstream: logLevel %q (default must be omitted), topic %q", up["logLevel"], up["topic"])
	}
	fourth := configureRun(t, dir, nil)
	for id, want := range answers {
		if got := fourth.prompts[id]; got != want {
			t.Errorf("run after --minimal offered %s=%q, want %q", id, got, want)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	// Downstream from its env file only, upstream from its properties file.
	empty := filepath.Join(t.TempDir(), "empty.properties")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var env []string
	for name, value := range readActive(t, filepath.Join(dir, "downstream-3.env")) {
		env = append(env, name+"="+value)
	}
	downstream := start(t, "downstream", empty, env)
	downstream.waitLog(t, "Using UDP receiver adapter", 30*time.Second)
	start(t, "upstream", filepath.Join(dir, "upstream-3.properties"), nil)

	var records []*kgo.Record
	want := map[string]bool{}
	for i := 0; i < 20; i++ {
		v := fmt.Sprintf("tc61-%d", i)
		want[v] = true
		records = append(records, &kgo.Record{Topic: source, Value: []byte(v)})
	}
	if err := client.ProduceSync(ctx, records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
	reader, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.ConsumeTopics(dest),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	got := map[string]bool{}
	deadline := time.Now().Add(90 * time.Second)
	for len(got) < len(want) {
		if time.Now().After(deadline) {
			t.Fatalf("received %d of %d events", len(got), len(want))
		}
		pollCtx, pollCancel := context.WithTimeout(ctx, time.Second)
		fetches := reader.PollFetches(pollCtx)
		pollCancel()
		fetches.EachRecord(func(r *kgo.Record) {
			if want[string(r.Value)] {
				got[string(r.Value)] = true
			}
		})
	}
}
