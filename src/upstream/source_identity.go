package upstream

import (
	"fmt"
	"regexp"

	"sitia.nu/airgap/src/internal/sourceidentity"
)

func (c *TransferConfiguration) setSourceSetting(key, value string) (bool, error) {
	stringsByKey := map[string]*string{
		"sourceId":     &c.sourceID,
		"topicPattern": &c.topicPattern,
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
	if !sourceidentity.Valid(c.sourceID) {
		return fmt.Errorf("sourceId must be 1..64 Kafka-safe ASCII characters without underscores")
	}
	return nil
}
