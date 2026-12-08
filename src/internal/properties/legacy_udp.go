package properties

import (
	"fmt"
	"strconv"
	"strings"
)

// RemovedUDPEncryption accepts only inert legacy settings, so upgrading an old
// configuration cannot silently turn encrypted traffic into plaintext.
func RemovedUDPEncryption(key, value string) (bool, error) {
	value = strings.TrimSpace(value)
	inert := false
	switch key {
	case "encryption":
		enabled, err := strconv.ParseBool(value)
		inert = value == "" || (err == nil && !enabled)
	case "publicKeyFile", "privateKeyFiles", "privateKeyGlob":
		inert = value == ""
	case "generateNewSymmetricKeyEvery", "keyExchangeMinIntervalSecs":
		n, err := strconv.Atoi(value)
		inert = value == "" || (err == nil && n == 0)
	default:
		return false, nil
	}
	if !inert {
		return true, fmt.Errorf("%s belongs to removed legacy UDP encryption; remove it and configure udpAuthEnabled=true with UDP authentication identities and trust", key)
	}
	return true, nil
}

func CheckRemovedUDPEnvironment(prefix string, lookup func(string) (string, bool)) error {
	for _, name := range []string{
		"ENCRYPTION", "PUBLIC_KEY_FILE", "PRIVATE_KEY_GLOB", "PRIVATE_KEY_FILES",
		"GENERATE_NEW_SYMMETRIC_KEY_EVERY", "KEY_EXCHANGE_MIN_INTERVAL_SECS",
	} {
		if value, ok := lookup(prefix + name); ok {
			if _, err := RemovedUDPEnvironment(prefix+name, prefix, value); err != nil {
				return fmt.Errorf("%s%s: %w", prefix, name, err)
			}
		}
	}
	return nil
}

func RemovedUDPEnvironment(name, prefix, value string) (bool, error) {
	if !strings.HasPrefix(name, prefix) {
		return false, nil
	}
	var key string
	switch strings.TrimPrefix(name, prefix) {
	case "ENCRYPTION":
		key = "encryption"
	case "PUBLIC_KEY_FILE":
		key = "publicKeyFile"
	case "PRIVATE_KEY_GLOB", "PRIVATE_KEY_FILES":
		key = "privateKeyFiles"
	case "GENERATE_NEW_SYMMETRIC_KEY_EVERY":
		key = "generateNewSymmetricKeyEvery"
	case "KEY_EXCHANGE_MIN_INTERVAL_SECS":
		key = "keyExchangeMinIntervalSecs"
	default:
		return false, nil
	}
	return RemovedUDPEncryption(key, value)
}
