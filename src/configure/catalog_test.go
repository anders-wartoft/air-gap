package configure

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"sitia.nu/airgap/src/internal/tcpack"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/udpauth"
)

// scanStrings collects string literals from the named functions of a Go
// package directory. With cases set it returns only case labels, map keys and
// operands compared with == or != (the shapes property switches use).
func scanStrings(t *testing.T, dir string, funcs []string, cases bool) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]bool{}
	for _, f := range funcs {
		wanted[f] = true
	}
	out := map[string]bool{}
	add := func(e ast.Expr) {
		if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil {
				out[s] = true
			}
		}
	}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || !wanted[fn.Name.Name] {
					continue
				}
				ast.Inspect(fn, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.CaseClause:
						if cases {
							for _, e := range n.List {
								add(e)
							}
						}
					case *ast.KeyValueExpr:
						if cases {
							add(n.Key)
						}
					case *ast.BinaryExpr:
						if cases && (n.Op == token.EQL || n.Op == token.NEQ) {
							if id, ok := n.X.(*ast.Ident); ok && id.Name == "key" {
								add(n.Y)
							}
						}
					case *ast.BasicLit:
						if !cases {
							add(n)
						}
					}
					return true
				})
			}
		}
	}
	return out
}

var camelKey = regexp.MustCompile(`^[a-z][A-Za-z0-9-]*$`)
var envSuffix = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

type parserSource struct {
	component  string
	dir        string
	parse      []string
	override   []string
	udpAuth    udpauth.Role
	tcpAck     bool
	notEnv     []string // literals in override functions that are not settings
	notKeys    []string // literals in parse functions that are not settings
	envMissing []string // settings with no environment override (none allowed)
}

var parserSources = []parserSource{
	{component: "upstream", dir: "../upstream", parse: []string{"ReadParameters", "setSourceSetting", "udpPacingSettings"},
		override: []string{"overrideConfiguration"}, udpAuth: udpauth.RoleSender, tcpAck: true,
		notEnv:  []string{"AIRGAP_TEST_UDP_PACING", "EMPTY_ENV_OVERRIDES", "INFO", "WARN", "DEBUG", "ERROR", "TCP", "UDP"},
		notKeys: []string{"true", "false", "kafka", "random", "udp", "tcp", "ca", "pin", "allow", "deny", "text", "json", "now", "auto", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}},
	{component: "downstream", dir: "../downstream", parse: []string{"readConfigurationFile"},
		override: []string{"overrideConfiguration"}, udpAuth: udpauth.RoleReceiver, tcpAck: true,
		notEnv:  []string{"EMPTY_ENV_OVERRIDES", "INFO", "WARN", "DEBUG", "ERROR"},
		notKeys: []string{"true", "false", "kafka", "cmd", "null", "udp", "tcp", "ca", "pin", "none", "allow", "require", "auto", "gzip", "snappy", "lz4", "zstd", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}},
	{component: "resend", dir: "../resend", parse: []string{"readParameters", "setSourceSetting"},
		override: []string{"overrideConfiguration"}, udpAuth: udpauth.RoleSender,
		notEnv:  []string{"EMPTY_ENV_OVERRIDES", "INFO", "WARN", "DEBUG", "ERROR"},
		notKeys: []string{"true", "false", "allow", "deny", "all", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}},
	{component: "create", dir: "../create", parse: []string{"readParameters"},
		override: []string{"overrideConfiguration"},
		notEnv:   []string{"EMPTY_ENV_OVERRIDES", "INFO", "WARN", "DEBUG", "ERROR"},
		notKeys:  []string{"true", "false", "all", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}},
}

func TestCatalogCoversEveryComponentSetting(t *testing.T) {
	for _, src := range parserSources {
		c := Find(src.component)
		if c == nil {
			t.Fatalf("component %s missing", src.component)
		}
		known := map[string]bool{}
		for _, s := range c.Settings {
			known[s.Key] = true
		}
		for alias := range c.Aliases {
			known[alias] = true
		}
		skip := map[string]bool{}
		for _, k := range src.notKeys {
			skip[k] = true
		}
		for key := range scanStrings(t, src.dir, src.parse, true) {
			if camelKey.MatchString(key) && !skip[key] && !known[key] {
				t.Errorf("%s: parser key %q is missing from the catalog", src.component, key)
			}
		}
		var delegated []string
		if src.udpAuth != 0 {
			delegated = append(delegated, udpauth.Properties(src.udpAuth)...)
		}
		if src.tcpAck {
			for _, e := range tcpack.Environment {
				delegated = append(delegated, e.Property)
			}
		}
		for _, o := range []string{logging.OptionFormat, logging.OptionHash, logging.OptionHashChain,
			logging.OptionSigningCertificate, logging.OptionSigningKey, logging.OptionSignerID, logging.OptionSigningEKU} {
			delegated = append(delegated, o)
		}
		for _, key := range delegated {
			if !known[key] {
				t.Errorf("%s: delegated key %q is missing from the catalog", src.component, key)
			}
		}
	}
}

func TestCatalogEnvironmentNamesMatchComponents(t *testing.T) {
	for _, src := range parserSources {
		c := Find(src.component)
		found := map[string]bool{}
		skip := map[string]bool{}
		for _, n := range src.notEnv {
			skip[n] = true
		}
		for s := range scanStrings(t, src.dir, src.override, false) {
			s = strings.TrimPrefix(s, c.EnvPrefix)
			if envSuffix.MatchString(s) && !strings.HasPrefix(s, "AIRGAP_TEST") && !skip[s] {
				found[s] = true
			}
		}
		if src.udpAuth != 0 {
			for _, e := range udpauth.Environment(src.udpAuth) {
				found[e.Name] = true
			}
		}
		if src.tcpAck {
			for _, e := range tcpack.Environment {
				found[e.Name] = true
			}
		}
		catalog := map[string]bool{}
		for _, s := range c.Settings {
			if !strings.HasPrefix(s.Env, c.EnvPrefix) {
				t.Errorf("%s.%s: env %q lacks prefix %s", c.Name, s.Key, s.Env, c.EnvPrefix)
				continue
			}
			suffix := strings.TrimPrefix(s.Env, c.EnvPrefix)
			catalog[suffix] = true
			if s.Logging {
				if want := logging.EnvironmentSuffix(s.Key); suffix != want {
					t.Errorf("%s.%s: env suffix %q, logging uses %q", c.Name, s.Key, suffix, want)
				}
				continue
			}
			if !found[suffix] {
				t.Errorf("%s.%s: component has no environment override %s", c.Name, s.Key, s.Env)
			}
		}
		for _, alias := range c.AliasEnv {
			catalog[strings.TrimPrefix(alias, c.EnvPrefix)] = true
		}
		for suffix := range found {
			if !catalog[suffix] {
				t.Errorf("%s: environment variable %s%s is missing from the catalog", c.Name, c.EnvPrefix, suffix)
			}
		}
	}
}

func TestCatalogCoversDedupEnvironment(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "java-streams", "src", "main", "java", "nu", "sitia", "airgap", "streams", "PartitionDedupApp.java"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`getenv\(\)\.getOrDefault\("([A-Z_]+)",\s*"([^"]*)"\)`)
	c := Find("dedup")
	matches := re.FindAllStringSubmatch(string(data), -1)
	if len(matches) < 20 {
		t.Fatalf("only %d dedup variables found", len(matches))
	}
	for _, m := range matches {
		s := c.Setting(m[1])
		if s == nil {
			t.Errorf("dedup %s missing from catalog", m[1])
			continue
		}
		if s.Default != m[2] {
			t.Errorf("dedup %s default %q, Java uses %q", m[1], s.Default, m[2])
		}
	}
}

func TestCatalogDefaultsMatchDelegatedPackages(t *testing.T) {
	for name, role := range map[string]udpauth.Role{"upstream": udpauth.RoleSender, "resend": udpauth.RoleSender, "downstream": udpauth.RoleReceiver} {
		settings := udpauth.NewSettings(role)
		for _, key := range udpauth.Properties(role) {
			want, _ := settings.Value(key)
			s := Find(name).Setting(key)
			if s == nil || s.Default != want {
				t.Errorf("%s.%s default mismatch", name, key)
			}
			if s != nil && s.Env != Find(name).EnvPrefix+udpauth.EnvironmentName(key) {
				t.Errorf("%s.%s env %q", name, key, s.Env)
			}
		}
	}
	d := tcpack.Defaults()
	for _, name := range []string{"upstream", "downstream"} {
		c := Find(name)
		for key, want := range map[string]int{"tcpAckMode": d.Mode, "tcpAckMaxInFlight": d.MaxInFlight,
			"tcpAckTimeoutMs": d.TimeoutMs, "tcpAckFlushIntervalMs": d.FlushIntervalMs} {
			if s := c.Setting(key); s == nil || s.Default != strconv.Itoa(want) {
				t.Errorf("%s.%s default mismatch", name, key)
			}
		}
	}
}

func TestCatalogSettingsAreSelfConsistent(t *testing.T) {
	for _, c := range Components() {
		seenKey, seenEnv := map[string]bool{}, map[string]bool{}
		for _, s := range c.Settings {
			if seenKey[s.Key] || seenEnv[s.Env] {
				t.Errorf("%s.%s duplicated", c.Name, s.Key)
			}
			seenKey[s.Key], seenEnv[s.Env] = true, true
			if strings.TrimSpace(s.Help) == "" {
				t.Errorf("%s.%s has no help", c.Name, s.Key)
			}
			if !s.OmitEmpty || s.Default != "" {
				if err := s.Check(s.Default); err != nil {
					t.Errorf("%s.%s default %q invalid: %v", c.Name, s.Key, s.Default, err)
				}
			}
			if s.Sample == s.Default {
				t.Errorf("%s.%s needs a sample different from the default", c.Name, s.Key)
			} else if err := s.Check(s.Sample); err != nil {
				t.Errorf("%s.%s sample %q invalid: %v", c.Name, s.Key, s.Sample, err)
			}
		}
	}
}

func TestSettingCheck(t *testing.T) {
	up := Find("upstream")
	for key, bad := range map[string]string{"targetPort": "70000", "transport": "sctp", "lostEventGuard": "yes", "eps": "fast", "udpAuthMaxKeyAgeSeconds": "0"} {
		if err := up.Setting(key).Check(bad); err == nil {
			t.Errorf("%s=%q accepted", key, bad)
		}
	}
	if err := up.Setting("payloadSize").Check("auto"); err != nil {
		t.Errorf("payloadSize=auto: %v", err)
	}
	if err := Find("downstream").Setting("mtu").Check("auto"); err != nil {
		t.Errorf("mtu=auto: %v", err)
	}
}
