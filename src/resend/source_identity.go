package resend

import (
	"encoding/json"
	"fmt"
	"strings"

	"sitia.nu/airgap/src/internal/sourceidentity"
)

func (c *TransferConfiguration) setSourceSetting(key, value string) (bool, error) {
	switch key {
	case "sourceId":
		c.sourceID = value
	case "sourceIdEnabled":
		if value != "true" && value != "false" {
			return true, fmt.Errorf("sourceIdEnabled must be true or false")
		}
		c.sourceIDEnabled = value == "true"
	case "topicTranslations":
		if err := json.Unmarshal([]byte(value), &c.sourceTopicTranslations); err != nil {
			return true, fmt.Errorf("invalid topicTranslations: %w", err)
		}
	default:
		return false, nil
	}
	return true, nil
}

func sourceScopedFilter(input JsonFilter, conf TransferConfiguration) (JsonFilter, int, error) {
	if !conf.sourceIDEnabled {
		return input, 0, nil
	}
	if !sourceidentity.Valid(conf.sourceID) {
		return JsonFilter{}, 0, fmt.Errorf("sourceIdEnabled requires the upstream's configured or confirmed sourceId")
	}
	upstreamTopics := make(map[string]string)
	for upstream, wire := range conf.sourceTopicTranslations {
		if !sourceidentity.ValidTopic(upstream) || !sourceidentity.ValidTopic(wire) || upstreamTopics[wire] != "" {
			return JsonFilter{}, 0, fmt.Errorf("source-mode topicTranslations must use Kafka-safe names without underscores and unique destinations")
		}
		upstreamTopics[wire] = upstream
	}
	output := JsonFilter{Type: input.Type, Results: make([]GapResult, 0, len(input.Results))}
	skipped := 0
	for _, result := range input.Results {
		if conf.sourceIDEnabled && conf.resendFileName != "" {
			source, topic, ok := strings.Cut(result.Topic, "_")
			if !ok {
				return JsonFilter{}, 0, fmt.Errorf("source-mode gap topic %q is missing a source identity", result.Topic)
			}
			if source != conf.sourceID {
				skipped++
				continue
			}
			result.Topic = topic
			if upstream := upstreamTopics[topic]; upstream != "" {
				result.Topic = upstream
			}
		}
		if !sourceidentity.ValidTopic(result.Topic) {
			return JsonFilter{}, 0, fmt.Errorf("unsupported resend topic %q; source bundles require the matching sourceId and sourceIdEnabled=true", result.Topic)
		}
		output.Results = append(output.Results, result)
	}
	return output, skipped, nil
}
