// Package configuretest checks that the airgap-configure catalog matches the
// real component parsers. Component packages call it from their tests, since
// only they can reach their unexported parsers.
package configuretest

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sitia.nu/airgap/src/configure"
)

// Harness binds a component's parsers. Properties parses a file on top of
// the defaults; Environment applies the process environment to the defaults.
// Normalize, when set, clears bookkeeping that records which keys were set
// explicitly, after checking that their values equal those in base.
type Harness[T any] struct {
	Component   string
	Defaults    func() T
	Properties  func(path string) (T, error)
	Environment func() T
	Normalize   func(t *testing.T, got *T, base T)
}

func (h Harness[T]) component(t *testing.T) *configure.Component {
	c := configure.Find(h.Component)
	if c == nil {
		t.Fatalf("component %s not in catalog", h.Component)
	}
	return c
}

func (h Harness[T]) parseProperties(t *testing.T, lines []string) T {
	t.Helper()
	path := filepath.Join(t.TempDir(), h.Component+".properties")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := h.Properties(path)
	if err != nil {
		t.Fatalf("parse %v: %v", lines, err)
	}
	return got
}

// clearEnvironment removes inherited component variables so only the test's
// own settings apply.
func clearEnvironment(t *testing.T, prefix string) {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, prefix) || name == "AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE" {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
	}
}

// Run checks every catalog setting is effective through both formats with
// its sample value, and that writing every default changes nothing.
func (h Harness[T]) Run(t *testing.T) {
	c := h.component(t)
	clearEnvironment(t, c.EnvPrefix)
	base := h.Defaults()
	for _, s := range c.Settings {
		if s.Logging {
			continue
		}
		s := s
		t.Run(s.Key, func(t *testing.T) {
			got := h.parseProperties(t, []string{s.Key + "=" + s.Sample})
			if reflect.DeepEqual(got, base) {
				t.Errorf("property %s=%s had no effect", s.Key, s.Sample)
			}
			t.Setenv(s.Env, s.Sample)
			if reflect.DeepEqual(h.Environment(), base) {
				t.Errorf("environment %s=%s had no effect", s.Env, s.Sample)
			}
		})
	}

	t.Run("defaults are no-ops", func(t *testing.T) {
		var lines []string
		for _, s := range c.Settings {
			if s.Logging || (s.OmitEmpty && s.Default == "") {
				continue
			}
			lines = append(lines, s.Key+"="+s.Default)
		}
		got := h.parseProperties(t, lines)
		if h.Normalize != nil {
			h.Normalize(t, &got, base)
		}
		if !reflect.DeepEqual(got, base) {
			t.Errorf("properties defaults changed the configuration:\n got %+v\nwant %+v", got, base)
		}

		t.Setenv(c.EnvPrefix+"EMPTY_ENV_OVERRIDES", "true")
		for _, s := range c.Settings {
			if s.Logging || (s.OmitEmpty && s.Default == "") {
				continue
			}
			t.Setenv(s.Env, s.Default)
		}
		got = h.Environment()
		if h.Normalize != nil {
			h.Normalize(t, &got, base)
		}
		if !reflect.DeepEqual(got, base) {
			t.Errorf("environment defaults changed the configuration:\n got %+v\nwant %+v", got, base)
		}
	})

	t.Run("empty environment values need the opt-in", func(t *testing.T) {
		var s *configure.Setting
		for i := range c.Settings {
			candidate := &c.Settings[i]
			if candidate.Kind == configure.KindString && candidate.Default != "" && !candidate.OmitEmpty && !candidate.Logging {
				s = candidate
				break
			}
		}
		if s == nil {
			t.Skip("no nonempty string setting")
		}
		t.Setenv(s.Env, "")
		if !reflect.DeepEqual(h.Environment(), base) {
			t.Fatalf("empty %s overrode without the opt-in", s.Env)
		}
		t.Setenv(c.EnvPrefix+"EMPTY_ENV_OVERRIDES", "true")
		if reflect.DeepEqual(h.Environment(), base) {
			t.Fatalf("empty %s did not override with the opt-in", s.Env)
		}
	})
}
