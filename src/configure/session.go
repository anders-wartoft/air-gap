package configure

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"sitia.nu/airgap/src/udpauth"
)

// AskFunc returns the user's answer to the prompt with the given id. Run
// prints the prompt itself; an empty answer accepts the default.
type AskFunc func(id, prompt string) (string, error)

var errGoBack = errors.New("go back")

// maxCheckRounds bounds re-prompting for incompatible settings.
const maxCheckRounds = 20

type session struct {
	values              Values
	ask                 AskFunc
	out                 io.Writer
	history             []string
	replayUntil         string
	calibrationFile     string
	calibrationTopic    string
	calibration         *Calibration
	calibrationOriginal Values
	calibrationApplied  Values
	inheritedDefaults   map[Ref]string
}

// Run loads dir, asks for every applicable setting and writes the next
// generation of configuration files. It writes nothing if asking fails.
func Run(dir string, o Options, ask AskFunc, out io.Writer) ([]string, error) {
	loaded, err := Load(dir)
	if err != nil {
		return nil, err
	}
	s := &session{values: loaded.Values, ask: ask, out: out}
	if loaded.Next > 1 {
		fmt.Fprintf(out, "Loaded generated configuration; new files will use generation %d.\n", loaded.Next)
	}
	for _, w := range loaded.Warnings {
		fmt.Fprintf(out, "warning: %s\n", w)
	}
	fmt.Fprintln(out, "Press Enter to accept the value in brackets, Esc to return to the previous question, or - for an empty value.")
	fmt.Fprintln(out, "Examples show valid syntax, not values to copy blindly. File paths refer to the machine running each component; files and certificates are checked there at startup. Prefer absolute paths beginning with /.")

	for {
		if err := s.askQuestions(); err != nil {
			if errors.Is(err, errGoBack) {
				continue
			}
			return nil, err
		}
		var err error
		done, err := s.checkAndRepair()
		if errors.Is(err, errGoBack) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if done {
			break
		}
	}

	paths, err := Write(dir, loaded.Next, s.values, o)
	if err != nil {
		return nil, err
	}
	fmt.Fprintln(out, "\nWrote:")
	for _, p := range paths {
		fmt.Fprintln(out, "  "+p)
	}
	return paths, nil
}

func (s *session) askQuestions() error {
	for i := range shared {
		if err := s.askShared(&shared[i]); err != nil {
			return err
		}
	}
	if err := s.askCalibration(); err != nil {
		return err
	}
	for _, c := range catalog {
		fmt.Fprintf(s.out, "\n== %s ==\n", c.Name)
		for i := range c.Settings {
			st := &c.Settings[i]
			if st.Deprecated || sharedRef(c.Name, st.Key) != nil || !st.IsActive(s.values[c.Name]) {
				continue
			}
			if err := s.askSetting(c, st); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *session) checkAndRepair() (bool, error) {
	for round := 0; ; round++ {
		var errs []Issue
		issues := Check(s.values)
		for _, i := range issues {
			if !i.Warning {
				errs = append(errs, i)
			}
		}
		if len(errs) == 0 {
			for _, i := range issues {
				fmt.Fprintln(s.out, i)
			}
			return true, nil
		}
		if round == maxCheckRounds {
			return false, fmt.Errorf("configuration is still incompatible: %s", errs[0].Message)
		}
		asked := map[string]bool{}
		for _, issue := range errs {
			fmt.Fprintln(s.out, issue)
			for _, r := range issue.Refs {
				if err := s.reask(r, asked); err != nil {
					return false, err
				}
			}
		}
	}
}

func (s *session) reask(r Ref, asked map[string]bool) error {
	if sh := sharedRef(r.Component, r.Key); sh != nil {
		if asked["shared."+sh.Name] {
			return nil
		}
		asked["shared."+sh.Name] = true
		return s.askSharedValue(sh, s.values[sh.Refs[0].Component][sh.Refs[0].Key], false)
	}
	if asked[r.String()] {
		return nil
	}
	asked[r.String()] = true
	c := Find(r.Component)
	return s.askSetting(c, c.Setting(r.Key))
}

// prompt asks until validate accepts the answer.
func (s *session) prompt(id, help, def string, validate func(string) error) (string, error) {
	if s.replayUntil != "" && s.replayUntil != id {
		return def, nil
	}
	if s.replayUntil == id {
		s.replayUntil = ""
	}
	for {
		fmt.Fprintln(s.out)
		if help != "" {
			fmt.Fprintf(s.out, "%s\n", help)
		}
		p := fmt.Sprintf("%s [%s]: ", id, def)
		fmt.Fprint(s.out, p)
		answer, err := s.ask(id, p)
		if err != nil {
			if errors.Is(err, errGoBack) {
				if len(s.history) == 0 {
					fmt.Fprintln(s.out, "Already at the first question.")
					continue
				}
				s.replayUntil = s.history[len(s.history)-1]
				s.history = s.history[:len(s.history)-1]
				return "", errGoBack
			}
			return "", fmt.Errorf("reading %s: %w", id, err)
		}
		answer = strings.TrimSpace(answer)
		switch answer {
		case "":
			answer = def
		case "-":
			answer = ""
		}
		if err := validate(answer); err != nil {
			fmt.Fprintf(s.out, "invalid: %v\n", err)
			continue
		}
		s.recordPrompt(id)
		return answer, nil
	}
}

func (s *session) recordPrompt(id string) {
	for i, previous := range s.history {
		if previous == id {
			s.history = s.history[:i]
			break
		}
	}
	s.history = append(s.history, id)
}

func settingValidator(st *Setting) func(string) error {
	return func(v string) error {
		if v == "" && st.OmitEmpty {
			return nil
		}
		return st.Check(v)
	}
}

func (s *session) askSetting(c *Component, st *Setting) error {
	ref := Ref{Component: c.Name, Key: st.Key}
	def := s.values[c.Name][st.Key]
	if st.Key == "udpAuthMaxExchangeBytes" &&
		(def == strconv.FormatInt(udpauth.DefaultMaxExchangeBytes, 10) ||
			def == strconv.FormatInt(udpauth.DefaultHybridAuthMaxExchangeBytes, 10)) {
		def = strconv.FormatInt(udpauth.DefaultExchangeBytes(
			s.values[c.Name]["udpAuthCryptoProfile"], s.values[c.Name]["udpAuthMode"]), 10)
	}
	if def == "" {
		switch st.Key {
		case "id", "groupID", "clientId":
			def = st.Suggest
			if def == "" {
				def = st.Default
			}
		}
	}
	inherited := false
	if st.SuggestFrom != nil {
		if s.inheritedDefaults == nil {
			s.inheritedDefaults = make(map[Ref]string)
		}
		source := s.values[st.SuggestFrom.Component][st.SuggestFrom.Key]
		priorDefault, wasInherited := s.inheritedDefaults[ref]
		if wasInherited && def == priorDefault {
			def, inherited = source, true
		} else if !wasInherited && def == st.Default && source != "" {
			def, inherited = source, true
		}
	}
	v, err := s.prompt(c.Name+"."+st.Key, st.promptHelp(), def, settingValidator(st))
	if err != nil {
		return err
	}
	if inherited && v == def {
		s.inheritedDefaults[ref] = def
	} else if s.inheritedDefaults != nil {
		delete(s.inheritedDefaults, ref)
	}
	s.values[c.Name][st.Key] = v
	return nil
}

func (s *session) askShared(sh *Shared) error {
	first := sh.Refs[0]
	if !refActive(s.values, first) {
		return nil
	}
	def := s.values[first.Component][first.Key]
	st := Find(first.Component).Setting(first.Key)
	var differing []string
	for _, r := range sh.Refs[1:] {
		value := s.values[r.Component][r.Key]
		if !refActive(s.values, r) || (sh.ignoreEmpty && value == "") {
			continue
		}
		if sh.ignoreEmpty && def == "" {
			def = value
			continue
		}
		if !st.equal(def, value) {
			differing = append(differing, r.String())
		}
	}
	require := false
	if len(differing) > 0 {
		if sh.Name == "udpAuthCryptoProfile" {
			// Classical and hybrid participants cannot exchange UDP traffic,
			// so neither loaded value is offered as a silent default.
			fmt.Fprintf(s.out, "warning: loaded configurations disagree on the UDP crypto profile (%s and %s); classical and hybrid-experimental cannot communicate, choose one explicitly\n", first, strings.Join(differing, ", "))
			def, require = "", true
		} else if sh.Name == "gapTopic" {
			fmt.Fprintf(s.out, "warning: loaded configurations disagree on the gap topic (%s and %s); choose it explicitly\n", first, strings.Join(differing, ", "))
			def, require = "", true
		} else {
			fmt.Fprintf(s.out, "warning: loaded configurations disagree on %s (%s differs from %s); offering %s's value\n", sh.Name, strings.Join(differing, ", "), first, first.Component)
		}
	}
	return s.askSharedValue(sh, def, require)
}

func (s *session) askSharedValue(sh *Shared, def string, require bool) error {
	first := sh.Refs[0]
	id := "shared." + sh.Name
	if s.replayUntil != "" && s.replayUntil != id {
		return nil
	}
	st := Find(first.Component).Setting(first.Key)
	validate := settingValidator(st)
	v, err := s.prompt(id, sh.Help+"\n"+st.promptHelp(), def, func(v string) error {
		if require && v == "" {
			return errors.New("a value is required")
		}
		return validate(v)
	})
	if err != nil {
		return err
	}
	for _, r := range sh.Refs {
		s.values[r.Component][r.Key] = v
	}
	return nil
}

func (s *session) askCalibration() error {
	help := "Kafka and UDP tuning: path to the JSON results of upstream --calibrate, or empty to keep the current values."
	cal := s.calibration
	fileWasSkipped := s.replayUntil != "" && s.replayUntil != "calibration.file"
	file, err := s.prompt("calibration.file", help, s.calibrationFile, func(path string) error {
		if path == "" {
			cal = nil
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil {
			cal, err = ParseCalibration(data)
		}
		return err
	})
	if err != nil {
		return err
	}
	if file != s.calibrationFile || s.replayUntil == "" {
		s.restoreCalibration()
		s.calibrationFile = file
		s.calibration = cal
	}
	if cal == nil {
		s.calibrationTopic = ""
		fmt.Fprintln(s.out, "warning: no calibration file; using loaded or default tuning values. Run upstream --calibrate and supply its results in a later run.")
		return nil
	}
	topics := cal.TopicNames()
	topic := s.calibrationTopic
	foundTopic := false
	for _, name := range topics {
		if name == topic {
			foundTopic = true
			break
		}
	}
	if !foundTopic {
		topic = topics[0]
	}
	topicWillBeAsked := s.replayUntil == "" || s.replayUntil == "calibration.topic"
	if len(topics) > 1 {
		topic, err = s.prompt("calibration.topic", "Calibrated topic whose recommendations to use: "+strings.Join(topics, ", "), topic, func(v string) error {
			for _, t := range topics {
				if t == v {
					return nil
				}
			}
			return fmt.Errorf("choose one of %s", strings.Join(topics, ", "))
		})
		if err != nil {
			return err
		}
	}
	if s.replayUntil != "" {
		return nil
	}
	if fileWasSkipped && topicWillBeAsked {
		s.restoreCalibration()
	}
	s.calibrationTopic = topic
	before := cloneValues(s.values)
	warnings, err := cal.Apply(topic, s.values)
	if err != nil {
		return err
	}
	s.recordCalibrationChanges(before, s.values)
	for _, w := range warnings {
		fmt.Fprintf(s.out, "warning: %s\n", w)
	}
	return nil
}

func (s *session) restoreCalibration() {
	for component, values := range s.calibrationApplied {
		for key, applied := range values {
			if s.values[component][key] == applied {
				s.values[component][key] = s.calibrationOriginal[component][key]
			}
		}
	}
	s.calibrationApplied = nil
	s.calibrationOriginal = nil
}

func (s *session) recordCalibrationChanges(before, after Values) {
	if s.calibrationOriginal == nil {
		s.calibrationOriginal = Values{}
	}
	s.calibrationApplied = Values{}
	for component, values := range after {
		for key, value := range values {
			if before[component][key] == value {
				continue
			}
			if s.calibrationOriginal[component] == nil {
				s.calibrationOriginal[component] = map[string]string{}
			}
			if _, exists := s.calibrationOriginal[component][key]; !exists {
				s.calibrationOriginal[component][key] = before[component][key]
			}
			if s.calibrationApplied[component] == nil {
				s.calibrationApplied[component] = map[string]string{}
			}
			s.calibrationApplied[component][key] = value
		}
	}
}

func cloneValues(values Values) Values {
	clone := Values{}
	for component, settings := range values {
		clone[component] = make(map[string]string, len(settings))
		for key, value := range settings {
			clone[component][key] = value
		}
	}
	return clone
}

// RunInteractive runs a session reading answers line by line from in.
func RunInteractive(dir string, o Options, in io.Reader, out io.Writer) ([]string, error) {
	r := bufio.NewReader(in)
	ask := func(id, prompt string) (string, error) {
		line, err := r.ReadString('\n')
		if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(out)
			}
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "\x1b" {
			return "", errGoBack
		}
		return line, nil
	}
	if f, ok := in.(*os.File); ok && isInteractiveTerminal(f) {
		ask = func(string, string) (string, error) { return readTerminalAnswer(f, out) }
	}
	return Run(dir, o, ask, out)
}
