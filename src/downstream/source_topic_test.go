package downstream

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

type sourceTopicTestClient struct {
	request func(kmsg.Request) (kmsg.Response, error)
	leader  func(int32) (int32, int32, error)
	refresh func()
}

func (c *sourceTopicTestClient) Request(_ context.Context, req kmsg.Request) (kmsg.Response, error) {
	return c.request(req)
}

func (c *sourceTopicTestClient) ForceMetadataRefresh() {
	if c.refresh != nil {
		c.refresh()
	}
}

func (c *sourceTopicTestClient) PartitionLeader(_ string, partition int32) (int32, int32, error) {
	if c.leader != nil {
		return c.leader(partition)
	}
	return -1, -1, nil
}

func sourceMetadata(count int, code int16) *kmsg.MetadataResponse {
	resp := kmsg.NewPtrMetadataResponse()
	resp.Topics = []kmsg.MetadataResponseTopic{{
		ErrorCode: code, Partitions: make([]kmsg.MetadataResponseTopicPartition, count),
	}}
	return resp
}

func TestSourceTopicUnavailableDropsWithCooldown(t *testing.T) {
	for _, failure := range []error{kerr.TopicAuthorizationFailed, errors.New("Kafka unavailable")} {
		t.Run(failure.Error(), func(t *testing.T) {
			requests := 0
			client := &sourceTopicTestClient{request: func(kmsg.Request) (kmsg.Response, error) {
				requests++
				return nil, failure
			}}
			p := newSourceTopicProvisioner(client, 2)
			p.topics["raw-1337-transfer"] = sourceTopicState{
				partitions: 2, checked: time.Now().Add(-2 * time.Minute),
			}
			for i := 0; i < 10; i++ {
				if err := p.ensure("raw-1337-transfer", 0); !errors.Is(err, errSourceTopicUnavailable) {
					t.Fatalf("drop error = %v", err)
				}
			}
			if requests != 1 || p.dropped != 9 || p.lastWarning.IsZero() {
				t.Fatalf("requests=%d, drops since warning=%d, last warning=%v", requests, p.dropped, p.lastWarning)
			}
			state := p.topics["raw-1337-transfer"]
			state.retryAfter = time.Now().Add(-time.Second)
			p.topics["raw-1337-transfer"] = state
			client.request = func(kmsg.Request) (kmsg.Response, error) { return sourceMetadata(2, 0), nil }
			if err := p.ensure("raw-1337-transfer", 0); err != nil {
				t.Fatalf("did not recover after cooldown: %v", err)
			}
		})
	}
}

func TestSourceTopicConcurrentProvisioningRaces(t *testing.T) {
	for _, sufficient := range []bool{false, true} {
		t.Run(fmt.Sprint(sufficient), func(t *testing.T) {
			metadataCalls, expansions := 0, 0
			client := &sourceTopicTestClient{request: func(req kmsg.Request) (kmsg.Response, error) {
				switch req := req.(type) {
				case *kmsg.MetadataRequest:
					if req.AllowAutoTopicCreation {
						t.Error("metadata must not enable broker auto-creation")
					}
					metadataCalls++
					if metadataCalls == 1 {
						return sourceMetadata(0, kerr.UnknownTopicOrPartition.Code), nil
					}
					if metadataCalls == 2 || !sufficient {
						if expansions > 0 && !sufficient {
							return nil, kerr.TopicAuthorizationFailed
						}
						return sourceMetadata(2, 0), nil
					}
					return sourceMetadata(5, 0), nil
				case *kmsg.CreateTopicsRequest:
					if req.Topics[0].NumPartitions != 2 {
						t.Fatalf("created with %d partitions, want default 2", req.Topics[0].NumPartitions)
					}
					resp := kmsg.NewPtrCreateTopicsResponse()
					resp.Topics = []kmsg.CreateTopicsResponseTopic{{ErrorCode: kerr.TopicAlreadyExists.Code}}
					return resp, nil
				case *kmsg.CreatePartitionsRequest:
					expansions++
					if req.Topics[0].Count != 5 {
						t.Fatalf("expanded to %d partitions, want 5", req.Topics[0].Count)
					}
					resp := kmsg.NewPtrCreatePartitionsResponse()
					resp.Topics = []kmsg.CreatePartitionsResponseTopic{{ErrorCode: kerr.InvalidPartitions.Code}}
					return resp, nil
				default:
					t.Fatalf("unexpected request %T", req)
					return nil, nil
				}
			}}
			err := newSourceTopicProvisioner(client, 2).ensure("raw-1337-transfer", 4)
			if sufficient && err != nil {
				t.Fatalf("verified expansion race failed: %v", err)
			}
			if !sufficient && !errors.Is(err, errSourceTopicUnavailable) {
				t.Fatalf("unverified expansion must drop, got %v", err)
			}
		})
	}
}

func TestSourceTopicRefreshesProducerAfterGrowth(t *testing.T) {
	refreshed := false
	client := &sourceTopicTestClient{
		request: func(kmsg.Request) (kmsg.Response, error) { return sourceMetadata(5, 0), nil },
		refresh: func() { refreshed = true },
		leader: func(partition int32) (int32, int32, error) {
			if partition == 0 || refreshed {
				return 1, 0, nil
			}
			return -1, -1, nil
		},
	}
	if err := newSourceTopicProvisioner(client, 2).ensure("raw-1337-transfer", 4); err != nil {
		t.Fatal(err)
	}
	if !refreshed {
		t.Fatal("producer metadata was not refreshed before enqueue")
	}
}
