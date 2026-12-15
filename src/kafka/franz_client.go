package kafka

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kversion"
	"sitia.nu/airgap/src/internal/envoverride"
	"sitia.nu/airgap/src/internal/tlspolicy"
	"sitia.nu/airgap/src/logging"
)

type hybridPolicy struct {
	required      bool
	tlsConfigured bool
}

var requireHybridKeyExchange atomic.Pointer[hybridPolicy]

// SetRequireHybridKeyExchange sets the effective policy before clients are created.
func SetRequireHybridKeyExchange(required, tlsConfigured bool) {
	requireHybridKeyExchange.Store(&hybridPolicy{required: required, tlsConfigured: tlsConfigured})
}

func ParseHybridKeyExchange(value string) (bool, error) {
	if value != "true" && value != "false" {
		return false, fmt.Errorf("kafkaTLSRequireHybridKeyExchange must be true or false")
	}
	return value == "true", nil
}

// HybridKeyExchangeFromEnvironment applies the global then component override.
func HybridKeyExchangeFromEnvironment(required bool, componentEnv string) (bool, error) {
	const global = "AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE"
	if value, ok := os.LookupEnv(global); ok {
		parsed, err := ParseHybridKeyExchange(value)
		if err != nil {
			return false, fmt.Errorf("%s: %w", global, err)
		}
		required = parsed
	}
	const suffix = "KAFKA_TLS_REQUIRE_HYBRID_KEY_EXCHANGE"
	prefix := strings.TrimSuffix(componentEnv, suffix)
	if value, ok := envoverride.Lookup(prefix, suffix); ok {
		parsed, err := ParseHybridKeyExchange(value)
		if err != nil {
			return false, fmt.Errorf("%s: %w", componentEnv, err)
		}
		required = parsed
	}
	return required, nil
}

var (
	requireMLDSAPeer atomic.Pointer[bool]
	mldsaWarning     sync.Once
)

// SetRequireMLDSAPeer sets the effective broker ML-DSA leaf policy before
// clients are created. Without it, FranzClientOptions falls back to the
// AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER environment variable.
func SetRequireMLDSAPeer(required bool) {
	requireMLDSAPeer.Store(&required)
}

func ParseMLDSAPeer(value string) (bool, error) {
	if value != "true" && value != "false" {
		return false, fmt.Errorf("kafkaTLSRequireMLDSAPeer must be true or false")
	}
	return value == "true", nil
}

// MLDSAPeerFromEnvironment applies the global then component override, in
// the same order as HybridKeyExchangeFromEnvironment.
func MLDSAPeerFromEnvironment(required bool, componentEnv string) (bool, error) {
	const global = "AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER"
	if value, ok := os.LookupEnv(global); ok {
		parsed, err := ParseMLDSAPeer(value)
		if err != nil {
			return false, fmt.Errorf("%s: %w", global, err)
		}
		required = parsed
	}
	const suffix = "KAFKA_TLS_REQUIRE_MLDSA_PEER"
	prefix := strings.TrimSuffix(componentEnv, suffix)
	if value, ok := envoverride.Lookup(prefix, suffix); ok {
		parsed, err := ParseMLDSAPeer(value)
		if err != nil {
			return false, fmt.Errorf("%s: %w", componentEnv, err)
		}
		required = parsed
	}
	return required, nil
}

type ConsumerSettings struct {
	ConfirmDelivery func(context.Context, *kgo.Record) error
	DeliveryWindow  int
	// DeliveryContext permits draining a fetched batch after the polling
	// context stops. Its owner must cancel it at the shutdown deadline.
	DeliveryContext      context.Context
	TopicPattern         bool
	FetchDefaultBytes    int32
	FetchMaxBytes        int32
	ChannelBufferSize    int
	MaxProcessingTime    time.Duration
	BeforeMessage        func(context.Context) error
	LegacyDelayedRead    bool
	StartupRetryInterval time.Duration
}

func FranzClientOptions(brokers, clientID string) ([]kgo.Opt, error) {
	hybrid := false
	pqPeer := false
	if configured := requireMLDSAPeer.Load(); configured != nil {
		pqPeer = *configured
	} else if value, ok := os.LookupEnv("AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER"); ok {
		var err error
		pqPeer, err = ParseMLDSAPeer(value)
		if err != nil {
			return nil, fmt.Errorf("AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER: %w", err)
		}
	}
	if configured := requireHybridKeyExchange.Load(); configured != nil {
		hybrid = configured.required
		if hybrid && !configured.tlsConfigured {
			return nil, fmt.Errorf("kafkaTLSRequireHybridKeyExchange requires Kafka TLS configuration")
		}
		if pqPeer && !configured.tlsConfigured {
			return nil, fmt.Errorf("kafkaTLSRequireMLDSAPeer requires Kafka TLS configuration")
		}
	} else if value, ok := os.LookupEnv("AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE"); ok {
		var err error
		hybrid, err = ParseHybridKeyExchange(value)
		if err != nil {
			return nil, fmt.Errorf("AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE: %w", err)
		}
	}
	if hybrid && tlsConfigParameters == nil {
		return nil, fmt.Errorf("kafkaTLSRequireHybridKeyExchange requires Kafka TLS configuration")
	}
	if pqPeer && tlsConfigParameters == nil {
		return nil, fmt.Errorf("kafkaTLSRequireMLDSAPeer requires Kafka TLS configuration")
	}
	versions := kversion.FromString(version)
	if versions == nil {
		return nil, fmt.Errorf("invalid Kafka protocol version %q", version)
	}
	opts := []kgo.Opt{
		kgo.SeedBrokers(strings.Split(brokers, ",")...),
		kgo.ClientID(clientID),
		kgo.MaxVersions(versions),
	}
	if tlsConfigParameters != nil {
		tlsConfig, err := createTLSConfig()
		if err != nil {
			return nil, fmt.Errorf("create Kafka TLS config: %w", err)
		}
		if hybrid {
			tlspolicy.RequireHybridKeyExchange(tlsConfig)
		}
		if pqPeer {
			tlspolicy.RequireMLDSAPeer(tlsConfig)
			mldsaWarning.Do(func() {
				logging.Logger.Warn(logging.Event(logging.EventConfigApplied), "Kafka ML-DSA peer policy does not require post-quantum CA signatures or key exchange")
			})
		}
		opts = append(opts, kgo.DialTLSConfig(tlsConfig))
	}
	return opts, nil
}
