package configure

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// AskFunc returns the user's answer to the prompt with the given id. Run
// prints the prompt itself; an empty answer accepts the default.
type AskFunc func(id, prompt string) (string, error)

// maxCheckRounds bounds re-prompting for incompatible settings.
const maxCheckRounds = 20

type session struct {
	values Values
	ask    AskFunc
	out    io.Writer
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
	fmt.Fprintln(out, "Press Enter to accept the value in brackets, or enter - for an empty value.")

	for i := range shared {
		if err := s.askShared(&shared[i]); err != nil {
			return nil, err
		}
	}
	if err := s.askCalibration(); err != nil {
		return nil, err
	}
	for _, c := range catalog {
		fmt.Fprintf(out, "\n== %s ==\n", c.Name)
		for i := range c.Settings {
			st := &c.Settings[i]
			if st.Deprecated || sharedRef(c.Name, st.Key) != nil || !st.IsActive(s.values[c.Name]) {
				continue
			}
			if err := s.askSetting(c, st); err != nil {
				return nil, err
			}
		}
	}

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
				fmt.Fprintln(out, i)
			}
			break
		}
		if round == maxCheckRounds {
			return nil, fmt.Errorf("configuration is still incompatible: %s", errs[0].Message)
		}
		asked := map[string]bool{}
		for _, issue := range errs {
			fmt.Fprintln(out, issue)
			for _, r := range issue.Refs {
				if err := s.reask(r, asked); err != nil {
					return nil, err
				}
			}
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
	for {
		if help != "" {
			fmt.Fprintf(s.out, "%s\n", help)
		}
		p := fmt.Sprintf("%s [%s]: ", id, def)
		fmt.Fprint(s.out, p)
		answer, err := s.ask(id, p)
		if err != nil {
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
		return answer, nil
	}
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
	v, err := s.prompt(c.Name+"."+st.Key, st.Help, s.values[c.Name][st.Key], settingValidator(st))
	if err != nil {
		return err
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
		if sh.Name == "gapTopic" {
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
	st := Find(first.Component).Setting(first.Key)
	validate := settingValidator(st)
	v, err := s.prompt("shared."+sh.Name, sh.Help, def, func(v string) error {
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
	var cal *Calibration
	_, err := s.prompt("calibration.file", help, "", func(path string) error {
		if path == "" {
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
	if cal == nil {
		fmt.Fprintln(s.out, "warning: no calibration file; using loaded or default tuning values. Run upstream --calibrate and supply its results in a later run.")
		return nil
	}
	topics := cal.TopicNames()
	topic := topics[0]
	if len(topics) > 1 {
		topic, err = s.prompt("calibration.topic", "Calibrated topic whose recommendations to use: "+strings.Join(topics, ", "), topics[0], func(v string) error {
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
	warnings, err := cal.Apply(topic, s.values)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintf(s.out, "warning: %s\n", w)
	}
	return nil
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
		return strings.TrimRight(line, "\r\n"), nil
	}
	return Run(dir, o, ask, out)
}
