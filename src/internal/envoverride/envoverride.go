// Package envoverride implements the environment override rule shared by the
// Go components: a nonempty variable overrides the properties file, and an
// explicitly empty one does too when <prefix>EMPTY_ENV_OVERRIDES=true.
package envoverride

import "os"

// EmptyOverrides reports whether explicitly empty variables override.
func EmptyOverrides(prefix string) bool {
	return os.Getenv(prefix+"EMPTY_ENV_OVERRIDES") == "true"
}

// Lookup returns the value of prefix+name and whether it overrides.
func Lookup(prefix, name string) (string, bool) {
	value, present := os.LookupEnv(prefix + name)
	if !present {
		return "", false
	}
	return value, value != "" || EmptyOverrides(prefix)
}
