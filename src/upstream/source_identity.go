package upstream

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"

	"sitia.nu/airgap/src/internal/sourceidentity"
)

func (c *TransferConfiguration) setSourceSetting(key, value string) (bool, error) {
	stringsByKey := map[string]*string{
		"sourceId": &c.sourceID, "sourceIdFile": &c.sourceIDFile,
		"sourceIdConfirmed": &c.sourceIDConfirmed,
		"topicPattern":      &c.topicPattern,
	}
	if dest := stringsByKey[key]; dest != nil {
		*dest = value
		return true, nil
	}
	if key != "sourceIdEnabled" {
		return false, nil
	}
	if value != "true" && value != "false" {
		return true, fmt.Errorf("%s must be true or false", key)
	}
	c.sourceIDEnabled = value == "true"
	return true, nil
}

func (c TransferConfiguration) validateTopicSelection() error {
	if c.topicPattern == "" {
		return nil
	}
	if !c.sourceIDEnabled || c.topic != "" {
		return fmt.Errorf("topicPattern requires sourceIdEnabled=true and an empty explicit topic list")
	}
	if _, err := regexp.Compile(c.topicPattern); err != nil {
		return fmt.Errorf("invalid topicPattern: %w", err)
	}
	return nil
}

func (c *TransferConfiguration) resolveSourceIdentity() error {
	if !c.sourceIDEnabled {
		return nil
	}
	targets := make(map[string]bool)
	for source, target := range c.translations {
		if !sourceidentity.ValidTopic(source) || !sourceidentity.ValidTopic(target) || targets[target] {
			return fmt.Errorf("source-mode topicTranslations must use Kafka-safe names without underscores and unique destinations")
		}
		targets[target] = true
	}
	if c.sourceID != "" {
		if !sourceidentity.Valid(c.sourceID) {
			return fmt.Errorf("sourceId must be 1..64 Kafka-safe ASCII characters without underscores")
		}
		return nil
	}
	if c.sourceIDFile == "" {
		return fmt.Errorf("sourceIdFile is required when sourceId is not configured")
	}
	info, err := os.Lstat(c.sourceIDFile)
	if errors.Is(err, os.ErrNotExist) {
		if c.sourceIDConfirmed != "" {
			return fmt.Errorf("confirmed source identity file %s is missing; restore it or configure the original sourceId", c.sourceIDFile)
		}
		number, err := rand.Int(rand.Reader, big.NewInt(900000))
		if err != nil {
			return fmt.Errorf("generate source identity: %w", err)
		}
		id := strconv.FormatInt(100000+number.Int64(), 10)
		file, err := os.OpenFile(c.sourceIDFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return fmt.Errorf("create source identity file: %w", err)
		}
		_, writeErr := file.WriteString(id + "\n")
		if writeErr == nil {
			writeErr = file.Sync()
		}
		closeErr := file.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return fmt.Errorf("persist source identity: %w", err)
		}
		return fmt.Errorf("generated sourceId %s in %s; verify uniqueness and set sourceIdConfirmed=%s before transmitting", id, c.sourceIDFile, id)
	}
	if err != nil {
		return fmt.Errorf("stat source identity: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("sourceIdFile must be a regular file, not a symlink or device")
	}
	file, err := os.Open(c.sourceIDFile)
	if err != nil {
		return fmt.Errorf("open source identity: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(file, 66))
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return fmt.Errorf("read source identity: %w", err)
	}
	id := strings.TrimSpace(string(data))
	if !sourceidentity.Valid(id) || len(data) > 65 {
		return fmt.Errorf("invalid persisted source identity in %s; restore the original identity", c.sourceIDFile)
	}
	if c.sourceIDConfirmed != id {
		return fmt.Errorf("verify uniqueness of sourceId %s and set sourceIdConfirmed=%s before transmitting", id, id)
	}
	c.sourceID = id
	return nil
}
