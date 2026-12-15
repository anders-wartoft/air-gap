package configure

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// script answers prompts by id; unlisted prompts accept the default. Each id
// may be answered several times, for example to test re-prompting.
type script struct {
	answers map[string][]string
	asked   []string
	prompts map[string][]string
	limit   int
}

func (s *script) ask(id, prompt string) (string, error) {
	s.asked = append(s.asked, id)
	if s.prompts == nil {
		s.prompts = make(map[string][]string)
	}
	s.prompts[id] = append(s.prompts[id], prompt)
	if s.limit > 0 && len(s.asked) > s.limit {
		return "", io.EOF
	}
	if list := s.answers[id]; len(list) > 0 {
		s.answers[id] = list[1:]
		return list[0], nil
	}
	return "", nil
}

func (s *script) lastPrompt(id string) string {
	if prompts := s.prompts[id]; len(prompts) > 0 {
		return prompts[len(prompts)-1]
	}
	return ""
}

func (s *script) count(id string) int {
	n := 0
	for _, a := range s.asked {
		if a == id {
			n++
		}
	}
	return n
}

func readValues(t *testing.T, dir string) Values {
	t.Helper()
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Values
}

func TestSessionAddsBlankLineBeforeQuestion(t *testing.T) {
	for _, help := range []string{"Kafka TLS certificate guidance.", ""} {
		t.Run(help, func(t *testing.T) {
			var out bytes.Buffer
			out.WriteString("upstream.groupID []: upstream\n")
			s := &session{
				out: &out,
				ask: func(string, string) (string, error) { return "", nil },
			}
			if _, err := s.prompt("upstream.certFile", help, "", func(string) error { return nil }); err != nil {
				t.Fatal(err)
			}
			want := "upstream.groupID []: upstream\n\n"
			if help != "" {
				want += help + "\n"
			}
			want += "upstream.certFile []: "
			if got := out.String(); got != want {
				t.Fatalf("output = %q, want %q", got, want)
			}
		})
	}
}

func TestSessionWritesDefaultsOnEnter(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{"upstream.topic": {"transfer"}}}
	var out bytes.Buffer
	paths, err := Run(dir, Options{}, s.ask, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(paths) != 9 || filepath.Base(paths[0]) != "upstream-1.properties" {
		t.Fatalf("paths = %v", paths)
	}
	for _, want := range []string{"shared.transport", "shared.gapTopic", "calibration.file", "upstream.id", "resend.id", "downstream.id", "create.limit", "dedup.WINDOW_SIZE"} {
		if s.count(want) != 1 {
			t.Errorf("%s asked %d times", want, s.count(want))
		}
		previous := -1
		for _, component := range []string{"upstream", "resend", "downstream", "create", "dedup"} {
			header := "\n== " + component + " ==\n"
			pos := strings.Index(out.String(), header)
			if pos <= previous {
				t.Fatalf("component %s missing or out of order", component)
			}
			previous = pos
		}
	}
	// Shared and inactive settings are not asked per component.
	for _, never := range []string{"upstream.transport", "downstream.transport", "dedup.GAP_TOPIC", "create.topic", "upstream.tcpTLSCAFile", "upstream.udpAuthSenderDN", "downstream.numReceivers", "upstream.encryption", "resend.encryption"} {
		if s.count(never) != 0 {
			t.Errorf("%s must not be asked", never)
		}
	}
	if !strings.Contains(out.String(), "calibration") {
		t.Error("missing calibration warning")
	}
	if readValues(t, dir)["upstream"]["topic"] != "transfer" {
		t.Fatal("answer not written")
	}
	values := readValues(t, dir)
	for _, component := range []string{"upstream", "downstream", "resend"} {
		if values[component]["id"] != component+"-1" || values[component]["logStatistics"] != "60" {
			t.Errorf("%s generated defaults = %v", component, values[component])
		}
	}
	for _, ref := range []Ref{{"upstream", "groupID"}, {"resend", "groupID"}, {"create", "groupID"}, {"downstream", "clientId"}} {
		if values[ref.Component][ref.Key] != ref.Component+"-1" {
			t.Errorf("%s generated identifier = %q", ref, values[ref.Component][ref.Key])
		}
	}
}

func TestSessionPreservesDeprecatedPartitionStartWithoutPrompting(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "source=kafka\ntopic=transfer\npartitionStartValue=3\n")
	writeFile(t, dir, "resend-1.properties", "partitionStartValue=5\npartitionStopValue=8\n")
	s := &script{answers: map[string][]string{}}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	values := readValues(t, dir)
	if s.count("resend.partitionStopValue") != 0 || values["resend"]["partitionStopValue"] != "8" {
		t.Fatal("resend partitionStopValue must be preserved without prompting")
	}
	for component, want := range map[string]string{"upstream": "3", "resend": "5"} {
		if s.count(component+".partitionStartValue") != 0 {
			t.Errorf("%s.partitionStartValue must not be asked", component)
		}
		if got := values[component]["partitionStartValue"]; got != want {
			t.Errorf("%s.partitionStartValue = %q, want preserved %q", component, got, want)
		}
	}
}

func TestSessionOffersDefaultsForEmptyIdentifiers(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "id=\nsource=kafka\ntopic=transfer\ngroupID=\nlogStatistics=0\n")
	writeFile(t, dir, "downstream-1.properties", "id=\nclientId=\n")
	writeFile(t, dir, "resend-1.properties", "id=\ngroupID=\n")
	writeFile(t, dir, "create-1.properties", "groupID=\n")
	s := &script{answers: map[string][]string{}}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	values := readValues(t, dir)
	for _, ref := range []Ref{
		{"upstream", "id"}, {"downstream", "id"}, {"resend", "id"},
		{"upstream", "groupID"}, {"resend", "groupID"}, {"create", "groupID"}, {"downstream", "clientId"},
	} {
		want := ref.Component + "-1"
		if !strings.Contains(s.lastPrompt(ref.String()), "["+want+"]") || values[ref.Component][ref.Key] != want {
			t.Errorf("%s offered %q and wrote %q, want %q", ref, s.lastPrompt(ref.String()), values[ref.Component][ref.Key], want)
		}
	}
	if values["upstream"]["logStatistics"] != "0" {
		t.Fatal("identifier fallback changed explicitly disabled statistics")
	}
}

func TestSessionInheritsKafkaConnectionDefaults(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{
		"upstream.source":             {"kafka"},
		"upstream.nic":                {"eth1"},
		"upstream.targetIP":           {"192.0.2.10"},
		"upstream.topic":              {"transfer"},
		"upstream.bootstrapServers":   {"upstream-broker:9093"},
		"upstream.certFile":           {"/certs/upstream.crt"},
		"upstream.keyFile":            {"/certs/upstream.key"},
		"upstream.keyPasswordFile":    {"/certs/upstream.key.pwd"},
		"upstream.caFile":             {"/certs/upstream-ca.crt"},
		"downstream.bootstrapServers": {"downstream-broker:9093"},
		"downstream.certFile":         {"/certs/downstream.crt"},
		"downstream.keyFile":          {"/certs/downstream.key"},
		"downstream.keyPasswordFile":  {"/certs/downstream.key.pwd"},
		"downstream.caFile":           {"/certs/downstream-ca.crt"},
	}}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
		t.Fatal(err)
	}

	for prompt, want := range map[string]string{
		"resend.nic":              "eth1",
		"resend.targetIP":         "192.0.2.10",
		"downstream.targetIP":     "192.0.2.10",
		"resend.bootstrapServers": "upstream-broker:9093",
		"resend.certFile":         "/certs/upstream.crt",
		"resend.keyFile":          "/certs/upstream.key",
		"resend.keyPasswordFile":  "/certs/upstream.key.pwd",
		"resend.caFile":           "/certs/upstream-ca.crt",
		"create.bootstrapServers": "downstream-broker:9093",
		"create.certFile":         "/certs/downstream.crt",
		"create.keyFile":          "/certs/downstream.key",
		"create.keyPasswordFile":  "/certs/downstream.key.pwd",
		"create.caFile":           "/certs/downstream-ca.crt",
	} {
		if got := s.lastPrompt(prompt); !strings.Contains(got, "["+want+"]") {
			t.Errorf("%s prompt %q does not default to %q", prompt, got, want)
		}
	}
}

func TestSessionDefaultsResendTopicFromUpstream(t *testing.T) {
	for _, tt := range []struct {
		name     string
		existing string
		answer   string
		want     string
	}{
		{name: "inherit topic list", want: "events,metrics"},
		{name: "preserve existing topic", existing: "recovery", want: "recovery"},
		{name: "preserve former suggestion", existing: "transfer", want: "transfer"},
		{name: "override suggestion", answer: "recovery", want: "recovery"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.existing != "" {
				writeFile(t, dir, "resend-1.properties", "topic="+tt.existing+"\n")
			}
			s := &script{answers: map[string][]string{
				"upstream.topic":   {"events,metrics"},
				"resend.topic":     {tt.answer},
				"dedup.RAW_TOPICS": {"events,metrics"},
			}}
			if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
				t.Fatal(err)
			}
			promptDefault := tt.existing
			if promptDefault == "" {
				promptDefault = "events,metrics"
			}
			if got := s.lastPrompt("resend.topic"); !strings.Contains(got, "["+promptDefault+"]") {
				t.Errorf("prompt = %q, want default %q", got, promptDefault)
			}
			if got := readValues(t, dir)["resend"]["topic"]; got != tt.want {
				t.Errorf("resend.topic = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSessionPreservesExplicitDownstreamBindAddress(t *testing.T) {
	dir := t.TempDir()
	first := &script{answers: map[string][]string{
		"upstream.targetIP":   {"192.0.2.10"},
		"downstream.targetIP": {"0.0.0.0"},
	}}
	if _, err := Run(dir, Options{}, first.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	second := &script{answers: map[string][]string{
		"upstream.targetIP": {"192.0.2.20"},
	}}
	if _, err := Run(dir, Options{}, second.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := second.lastPrompt("downstream.targetIP"); !strings.Contains(got, "[0.0.0.0]") {
		t.Fatalf("explicit bind address replaced in prompt: %s", got)
	}
	if got := readValues(t, dir)["downstream"]["targetIP"]; got != "0.0.0.0" {
		t.Fatalf("explicit bind address replaced: %s", got)
	}
}

func TestSessionExplainsAndValidatesLogHash(t *testing.T) {
	s := &script{answers: map[string][]string{
		"upstream.topic": {"transfer"}, "resend.hash": {"md5", "sha256"},
	}}
	var out bytes.Buffer
	if _, err := Run(t.TempDir(), Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	if s.count("resend.hash") != 2 {
		t.Fatal("invalid log hash must be re-prompted")
	}
	for _, help := range []string{"SHA256", "SHA3-512", "Example:", "clientAuth", "CA:FALSE", "at the start of this resend run"} {
		if !strings.Contains(out.String(), help) {
			t.Errorf("missing help %q", help)
		}
	}
}

func TestSessionReloadsAndIncrementsGeneration(t *testing.T) {
	dir := t.TempDir()
	first := &script{answers: map[string][]string{
		"upstream.topic": {"transfer"}, "upstream.id": {"up-a"}, "shared.gapTopic": {"holes"},
		"upstream.groupID": {"existing-reader"}, "create.groupID": {"existing-create"},
		"upstream.logStatistics": {"0"}, "downstream.clientId": {"existing-writer"},
	}}
	if _, err := Run(dir, Options{}, first.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	second := &script{answers: map[string][]string{"downstream.id": {"down-b"}}}
	var out bytes.Buffer
	paths, err := Run(dir, Options{}, second.ask, &out)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(paths[0]) != "upstream-2.properties" {
		t.Fatalf("paths = %v", paths)
	}
	if !strings.Contains(out.String(), "upstream.id [up-a]") {
		t.Fatalf("loaded value not offered as default:\n%s", out.String())
	}
	v := readValues(t, dir)
	if v["upstream"]["id"] != "up-a" || v["downstream"]["id"] != "down-b" || v["dedup"]["GAP_TOPIC"] != "holes" || v["create"]["topic"] != "holes" {
		t.Fatalf("values = %q %q %q %q", v["upstream"]["id"], v["downstream"]["id"], v["dedup"]["GAP_TOPIC"], v["create"]["topic"])
	}
	if v["upstream"]["groupID"] != "existing-reader" || v["create"]["groupID"] != "existing-create" ||
		v["upstream"]["logStatistics"] != "0" || v["downstream"]["clientId"] != "existing-writer" {
		t.Fatal("new suggestions replaced saved identifiers or explicitly disabled statistics")
	}
	if _, err := os.Stat(filepath.Join(dir, "upstream-1.properties")); err != nil {
		t.Fatal("older generation must be kept")
	}
}

func TestSessionRepromptsInvalidInput(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{"upstream.topic": {"transfer"}, "shared.targetPort": {"99999", "4321"}}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	if s.count("shared.targetPort") != 2 || !strings.Contains(out.String(), "invalid") {
		t.Fatalf("invalid input not re-prompted:\n%s", out.String())
	}
	v := readValues(t, dir)
	if v["upstream"]["targetPort"] != "4321" || v["downstream"]["targetPort"] != "4321" || v["resend"]["targetPort"] != "4321" {
		t.Fatal("shared answer not applied to all components")
	}
}

func TestSessionAsksConditionalSettings(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{
		"upstream.topic":         {"transfer"},
		"shared.transport":       {"tcp"},
		"upstream.tcpTLSEnabled": {"true"},
	}}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	if s.count("upstream.tcpTLSCAFile") != 1 || s.count("upstream.udpPacingDatagramsPerSecond") != 0 || s.count("shared.udpAuthEnabled") != 0 {
		t.Fatalf("conditional prompts wrong: %v", s.asked)
	}
}

func TestSessionRepromptsIncompatibleSettings(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{
		"upstream.topic":           {"transfer"},
		"upstream.maxNrMessages":   {"8192"},
		"downstream.maxNrMessages": {"", "8192"},
	}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	if s.count("downstream.maxNrMessages") != 2 || !strings.Contains(out.String(), "maxNrMessages") {
		t.Fatalf("incompatible setting not re-prompted:\n%s", out.String())
	}
}

func TestSessionAbortOnEOFWritesNothing(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{}, limit: 5}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatal("aborted session wrote files")
	}
}

func TestSessionAppliesCalibrationAndRetriesBadFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "cal.json")
	bad := filepath.Join(dir, "bad.json")
	writeFile(t, dir, "cal.json", calibrationV2)
	writeFile(t, dir, "bad.json", "{")
	s := &script{answers: map[string][]string{
		"upstream.topic":    {"transfer"},
		"calibration.file":  {bad, good},
		"calibration.topic": {"logs"},
	}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	if s.count("calibration.file") != 2 {
		t.Fatalf("bad calibration file not re-asked:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "upstream.udpPacingDatagramsPerSecond [12000]") {
		t.Fatalf("calibration not used as default:\n%s", out.String())
	}
	if readValues(t, dir)["downstream"]["numWorkers"] != "2" {
		t.Fatal("calibrated numWorkers not written")
	}
}

func TestSessionWarnsOnLoadedDisagreement(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "targetPort=1111\ntopic=transfer\n")
	writeFile(t, dir, "downstream-1.properties", "targetPort=2222\n")
	writeFile(t, dir, "create-1.properties", "topic=holes\n")
	s := &script{answers: map[string][]string{"shared.gapTopic": {"", "holes"}}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "shared.targetPort [1111]") || !strings.Contains(text, "targetPort") {
		t.Fatalf("upstream value must be offered with a warning:\n%s", text)
	}
	// Gap topic disagreement has no default: the user must choose.
	if s.count("shared.gapTopic") != 2 || !strings.Contains(text, "shared.gapTopic []") {
		t.Fatalf("gap topic choice not required:\n%s", text)
	}
}

func TestSessionGoBackReasksPreviousQuestion(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{"upstream.topic": {"transfer"}}}
	transportCalls, portCalls := 0, 0
	ask := func(id, prompt string) (string, error) {
		switch id {
		case "shared.transport":
			transportCalls++
			if transportCalls == 1 {
				return "udp", nil
			}
			return "tcp", nil
		case "shared.targetPort":
			portCalls++
			if portCalls == 1 {
				return "", errGoBack
			}
			return "4321", nil
		default:
			return s.ask(id, prompt)
		}
	}
	if _, err := Run(dir, Options{}, ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	if transportCalls != 2 || portCalls != 2 {
		t.Fatalf("transport asked %d times and port asked %d times", transportCalls, portCalls)
	}
	values := readValues(t, dir)
	if values["upstream"]["transport"] != "tcp" || values["downstream"]["transport"] != "tcp" {
		t.Fatalf("backtracked transport was not applied: %q, %q",
			values["upstream"]["transport"], values["downstream"]["transport"])
	}
	if values["upstream"]["targetPort"] != "4321" || values["downstream"]["targetPort"] != "4321" {
		t.Fatalf("target port answer was not applied: %q, %q",
			values["upstream"]["targetPort"], values["downstream"]["targetPort"])
	}
}

func TestSessionGoBackAtFirstQuestionRepeatsIt(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{"upstream.topic": {"transfer"}}}
	firstID := ""
	first := true
	ask := func(id, prompt string) (string, error) {
		if first {
			first = false
			firstID = id
			return "", errGoBack
		}
		return s.ask(id, prompt)
	}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, ask, &out); err != nil {
		t.Fatal(err)
	}
	if firstID == "" || s.count(firstID) != 1 || !strings.Contains(out.String(), "Already at the first question.") {
		t.Fatalf("first question was not repeated after Esc:\n%s", out.String())
	}
}

func TestSessionGoBackReevaluatesConditionalQuestions(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{"upstream.topic": {"transfer"}}}
	authCalls := 0
	back := false
	ask := func(id, prompt string) (string, error) {
		switch id {
		case "shared.transport":
			return "udp", nil
		case "shared.udpAuthEnabled":
			authCalls++
			if authCalls == 1 {
				return "true", nil
			}
			return "false", nil
		case "shared.udpAuthRecipientDN":
			if !back {
				back = true
				return "", errGoBack
			}
		case "shared.udpAuthMode":
			if back {
				return "", errGoBack
			}
		case "shared.udpAuthCryptoProfile":
			if back {
				return "", errGoBack
			}
		}
		return s.ask(id, prompt)
	}
	if _, err := Run(dir, Options{}, ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	if authCalls != 2 || s.count("shared.udpAuthRecipientDN") != 0 {
		t.Fatalf("auth enablement asked %d times and recipient DN %d times",
			authCalls, s.count("shared.udpAuthRecipientDN"))
	}
	values := readValues(t, dir)
	if values["upstream"]["udpAuthEnabled"] != "false" || values["downstream"]["udpAuthEnabled"] != "false" {
		t.Fatal("disabled UDP auth was not applied consistently")
	}
}

func TestSessionGoBackToCalibrationTopicReplacesRecommendations(t *testing.T) {
	dir := t.TempDir()
	calibrationPath := filepath.Join(dir, "calibration.json")
	if err := os.WriteFile(calibrationPath, []byte(calibrationV2), 0600); err != nil {
		t.Fatal(err)
	}
	s := &script{answers: map[string][]string{
		"calibration.file":  {calibrationPath},
		"calibration.topic": {"logs", "metrics"},
		"upstream.topic":    {"transfer"},
	}}
	back := false
	ask := func(id, prompt string) (string, error) {
		if id == "upstream.id" && !back {
			back = true
			return "", errGoBack
		}
		return s.ask(id, prompt)
	}
	if _, err := Run(dir, Options{}, ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	if s.count("calibration.topic") != 2 {
		t.Fatalf("calibration topic asked %d times", s.count("calibration.topic"))
	}
	values := readValues(t, dir)
	if values["upstream"]["udpPacingDatagramsPerSecond"] != "0" {
		t.Fatalf("recommendation from the old topic was retained: %q",
			values["upstream"]["udpPacingDatagramsPerSecond"])
	}
}

func TestRunInteractiveTreatsEscapeLineAsBack(t *testing.T) {
	dir := t.TempDir()
	input := strings.NewReader("\n\x1b\n")
	var out bytes.Buffer
	if _, err := RunInteractive(dir, Options{}, input, &out); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want EOF after the backtracked prompt", err)
	}
	if strings.Count(out.String(), "shared.transport [") != 2 {
		t.Fatalf("escape did not return to the previous prompt:\n%s", out.String())
	}
}

func TestSessionPreservesKafkaPassthroughWithoutPrinting(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "dedup-1.env", "KAFKA_SASL_JAAS_CONFIG='very secret'\n")
	writeFile(t, dir, "upstream-1.properties", "topic=transfer\n")
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, (&script{answers: map[string][]string{}}).ask, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "very secret") {
		t.Fatal("KAFKA_ value printed")
	}
	data, err := os.ReadFile(filepath.Join(dir, "dedup-2.env"))
	if err != nil || !strings.Contains(string(data), "KAFKA_SASL_JAAS_CONFIG='very secret'") {
		t.Fatalf("KAFKA_ entry not preserved: %v\n%s", err, data)
	}
}

func TestMinimalSessionRoundTrips(t *testing.T) {
	dir := t.TempDir()
	first := &script{answers: map[string][]string{"upstream.topic": {"transfer"}, "downstream.id": {"down-min"}}}
	if _, err := Run(dir, Options{Minimal: true}, first.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	minimal := readValues(t, dir)
	data, err := os.ReadFile(filepath.Join(dir, "downstream-1.properties"))
	if err != nil {
		t.Fatal(err)
	}
	active, _, err := ParseProperties(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range active {
		if s := Find("downstream").Setting(e.Name); s != nil && s.equal(e.Value, s.Default) {
			t.Errorf("default %s=%s written in minimal mode", e.Name, e.Value)
		}
	}
	if !strings.Contains(string(data), "id=down-min") {
		t.Fatalf("non-default value missing:\n%s", data)
	}
	// A normal run on minimal files keeps every value.
	if _, err := Run(dir, Options{}, (&script{}).ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	full := readValues(t, dir)
	for c, values := range minimal {
		for k, v := range values {
			if full[c][k] != v {
				t.Errorf("%s.%s: minimal %q, full %q", c, k, v, full[c][k])
			}
		}
	}
	if full["upstream"]["topic"] != "transfer" {
		t.Fatal("answer lost")
	}
}
