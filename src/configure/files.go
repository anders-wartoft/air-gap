package configure

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"sitia.nu/airgap/src/internal/properties"
)

// Loaded is the state recovered from a configuration directory.
type Loaded struct {
	Values Values
	// Generations holds the generation loaded per component; 0 means none.
	Generations map[string]int
	// Next is the generation number for the next written set.
	Next     int
	Warnings []string
}

var generatedFile = regexp.MustCompile(`^(upstream|resend|downstream|create|dedup)-(\d+)\.(properties|env)$`)

// CheckDirectory verifies dir exists and is readable and writable.
func CheckDirectory(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("configuration directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("configuration directory %s is not a directory", dir)
	}
	if _, err := os.ReadDir(dir); err != nil {
		return fmt.Errorf("configuration directory %s is not readable: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".airgap-configure-*")
	if err != nil {
		return fmt.Errorf("configuration directory %s is not writable: %w", dir, err)
	}
	name := f.Name()
	f.Close()
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("configuration directory %s: removing write probe: %w", dir, err)
	}
	return nil
}

// Load reads the highest generation of each component's files in dir.
func Load(dir string) (Loaded, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Loaded{}, err
	}
	loaded := Loaded{Values: Values{}, Generations: map[string]int{}, Next: 1}
	for _, e := range entries {
		m := generatedFile.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() {
			continue
		}
		gen, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		if gen > loaded.Generations[m[1]] {
			loaded.Generations[m[1]] = gen
		}
		if gen >= loaded.Next {
			loaded.Next = gen + 1
		}
	}
	for _, c := range catalog {
		gen := loaded.Generations[c.Name]
		if gen == 0 {
			loaded.Values[c.Name] = c.suggestions()
			continue
		}
		values, warnings, err := loadComponent(dir, c, gen)
		if err != nil {
			return Loaded{}, err
		}
		loaded.Values[c.Name] = values
		loaded.Warnings = append(loaded.Warnings, warnings...)
	}
	return loaded, nil
}

func readOptional(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

func loadComponent(dir string, c *Component, gen int) (map[string]string, []string, error) {
	values := c.Defaults()
	source := map[string]string{}
	fromProperties := map[string]string{}
	var warnings []string

	propsName := fmt.Sprintf("%s-%d.properties", c.Name, gen)
	var propsActive []Entry
	if c.Properties {
		data, ok, err := readOptional(filepath.Join(dir, propsName))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", propsName, err)
		}
		if ok {
			active, preserved, err := ParseProperties(data)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", propsName, err)
			}
			for _, e := range preserved {
				if handled, _ := properties.RemovedUDPEncryption(e.Name, e.Value); handled {
					continue
				}
				key, err := c.propertyKey(e.Name)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: %w", propsName, err)
				}
				values[key] = e.Value
			}
			propsActive = active
		}
	}

	envName := fmt.Sprintf("%s-%d.env", c.Name, gen)
	data, ok, err := readOptional(filepath.Join(dir, envName))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", envName, err)
	}
	var envActive []Entry
	optIn := c.EnvPrefix == ""
	if ok {
		active, preserved, err := ParseEnv(data)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", envName, err)
		}
		for _, e := range preserved {
			if handled, _ := properties.RemovedUDPEnvironment(e.Name, c.EnvPrefix, e.Value); handled {
				continue
			}
			s := c.settingByEnv(e.Name)
			if s == nil {
				return nil, nil, fmt.Errorf("%s: unknown variable %s", envName, e.Name)
			}
			values[s.Key] = e.Value
		}
		for _, e := range active {
			if c.EnvPrefix != "" && e.Name == c.EnvPrefix+emptyOverrides {
				optIn = strings.EqualFold(strings.TrimSpace(e.Value), "true")
				continue
			}
			envActive = append(envActive, e)
		}
	}

	for _, e := range propsActive {
		if handled, err := properties.RemovedUDPEncryption(e.Name, e.Value); handled {
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", propsName, err)
			}
			continue
		}
		key, err := c.propertyKey(e.Name)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", propsName, err)
		}
		values[key], source[key], fromProperties[key] = e.Value, propsName, e.Value
	}
	for _, e := range envActive {
		if handled, err := properties.RemovedUDPEnvironment(e.Name, c.EnvPrefix, e.Value); handled {
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", envName, err)
			}
			continue
		}
		if c.EnvPrefix == "" && strings.HasPrefix(e.Name, kafkaPassthrough) && c.Setting(e.Name) == nil {
			values[e.Name] = e.Value
			continue
		}
		s := c.settingByEnv(e.Name)
		if s == nil {
			return nil, nil, fmt.Errorf("%s: unknown variable %s", envName, e.Name)
		}
		if e.Value == "" && !optIn {
			continue
		}
		if p, ok := fromProperties[s.Key]; ok && !s.equal(p, e.Value) {
			warnings = append(warnings, fmt.Sprintf("%s: %s overrides a different %s value from %s", c.Name, e.Name, s.Key, propsName))
		}
		values[s.Key], source[s.Key] = e.Value, envName
	}

	for i := range c.Settings {
		s := &c.Settings[i]
		v := values[s.Key]
		if !s.IsActive(values) || (v == "" && s.OmitEmpty) {
			continue
		}
		if err := s.Check(v); err != nil {
			file := source[s.Key]
			if file == "" {
				file = c.Name + "-" + strconv.Itoa(gen)
			}
			return nil, nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	return values, warnings, nil
}

func (c *Component) propertyKey(name string) (string, error) {
	if c.Setting(name) != nil {
		return name, nil
	}
	if key, ok := c.Aliases[name]; ok {
		return key, nil
	}
	return "", fmt.Errorf("unknown setting %s", name)
}

// Write creates generation gen of every component's files in dir, never
// overwriting existing files. On failure it removes the files it created.
func Write(dir string, gen int, values Values, o Options) ([]string, error) {
	type file struct {
		name string
		data []byte
	}
	var files []file
	for _, c := range catalog {
		base := fmt.Sprintf("%s-%d", c.Name, gen)
		if c.Properties {
			data, err := FormatProperties(c, values[c.Name], o)
			if err != nil {
				return nil, err
			}
			files = append(files, file{base + ".properties", data})
		}
		data, err := FormatEnv(c, values[c.Name], o)
		if err != nil {
			return nil, err
		}
		files = append(files, file{base + ".env", data})
	}

	var created []string
	cleanup := func(cause error) error {
		var errs []error
		for _, p := range created {
			if err := os.Remove(p); err != nil {
				errs = append(errs, fmt.Errorf("cleanup: %w", err))
			}
		}
		return errors.Join(append([]error{cause}, errs...)...)
	}
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, cleanup(err)
		}
		created = append(created, path)
		_, werr := out.Write(f.data)
		if cerr := out.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return nil, cleanup(fmt.Errorf("%s: %w", path, werr))
		}
	}
	return created, nil
}
