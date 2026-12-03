package tcpacktest

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func recoveryACL(t *testing.T, ctx context.Context, client *kgo.Client, resource kmsg.ACLResourceType, name string, operation kmsg.ACLOperation, deny bool) {
	t.Helper()
	if deny {
		req := kmsg.NewPtrCreateACLsRequest()
		for _, permission := range []kmsg.ACLPermissionType{kmsg.ACLPermissionTypeAllow, kmsg.ACLPermissionTypeDeny} {
			entry := kmsg.NewCreateACLsRequestCreation()
			entry.ResourceType, entry.ResourceName = resource, name
			entry.Principal, entry.Host = "User:ANONYMOUS", "*"
			entry.Operation, entry.PermissionType = operation, permission
			if permission == kmsg.ACLPermissionTypeAllow {
				entry.Operation = kmsg.ACLOperationAll
			}
			req.Creations = append(req.Creations, entry)
		}
		resp, err := req.RequestWith(ctx, client)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Results) != 2 {
			t.Fatalf("unexpected ACL creation response: %+v", resp)
		}
		for _, result := range resp.Results {
			if err := kerr.ErrorForCode(result.ErrorCode); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	req := kmsg.NewPtrDeleteACLsRequest()
	filter := kmsg.NewDeleteACLsRequestFilter()
	filter.ResourceType, filter.ResourceName = resource, &name
	filter.Operation, filter.PermissionType = operation, kmsg.ACLPermissionTypeDeny
	req.Filters = []kmsg.DeleteACLsRequestFilter{filter}
	resp, err := req.RequestWith(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 || len(resp.Results[0].MatchingACLs) != 1 {
		t.Fatalf("unexpected ACL deletion response: %+v", resp)
	}
	if err := kerr.ErrorForCode(resp.Results[0].ErrorCode); err != nil {
		t.Fatal(err)
	}
	if err := kerr.ErrorForCode(resp.Results[0].MatchingACLs[0].ErrorCode); err != nil {
		t.Fatal(err)
	}
}

func TestACKSourceSeparatedACLAndOutageRecovery(t *testing.T) {
	sourceBroker, targetBroker := os.Getenv("AIRGAP_RECOVERY_SOURCE_BROKER"), os.Getenv("AIRGAP_RECOVERY_TARGET_BROKER")
	if sourceBroker == "" || targetBroker == "" || os.Getenv("AIRGAP_ACK_CONTROL_DIR") == "" {
		t.Skip("TC-58 isolated source and ACL-enabled target Kafka brokers are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	source, err := kgo.NewClient(kgo.SeedBrokers(sourceBroker), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := kgo.NewClient(kgo.SeedBrokers(targetBroker))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	topic := fmt.Sprintf("recovery%d", time.Now().UnixNano())
	raw := "raw-B-" + topic
	create := kmsg.NewPtrCreateTopicsRequest()
	create.Topics = []kmsg.CreateTopicsRequestTopic{{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}}
	created, err := create.RequestWith(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(created.Topics) != 1 || created.Topics[0].ErrorCode != 0 {
		t.Fatalf("source creation failed: %+v", created)
	}
	f := &fixture{ctx: ctx, client: source, source: topic, dest: raw}
	sourceOffset := func(partition int32) int64 {
		t.Helper()
		req := kmsg.NewPtrOffsetFetchRequest()
		req.Group = topic + "-now"
		req.Topics = []kmsg.OffsetFetchRequestTopic{{Topic: topic, Partitions: []int32{partition}}}
		resp, err := req.RequestWith(ctx, source)
		if err != nil {
			t.Fatal(err)
		}
		if resp.ErrorCode != 0 || len(resp.Topics) != 1 || len(resp.Topics[0].Partitions) != 1 ||
			resp.Topics[0].Partitions[0].ErrorCode != 0 {
			t.Fatalf("unexpected source offset response: %+v", resp)
		}
		return resp.Topics[0].Partitions[0].Offset
	}
	rawPartitions := func() int {
		t.Helper()
		req := kmsg.NewPtrMetadataRequest()
		req.Topics = []kmsg.MetadataRequestTopic{{Topic: &raw}}
		resp, err := req.RequestWith(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Topics) != 1 {
			t.Fatalf("unexpected raw metadata response: %+v", resp)
		}
		if resp.Topics[0].ErrorCode == kerr.UnknownTopicOrPartition.Code {
			return 0
		}
		if err := kerr.ErrorForCode(resp.Topics[0].ErrorCode); err != nil {
			t.Fatal(err)
		}
		return len(resp.Topics[0].Partitions)
	}
	expected := make(map[string]*kgo.Record)
	produce := func(partition int32, first, count int) {
		t.Helper()
		records := make([]*kgo.Record, 0, count)
		for offset := first; offset < first+count; offset++ {
			key := fmt.Sprintf("B_%s_%d_%d", topic, partition, offset)
			value := fmt.Sprintf("event-%d-%d", partition, offset)
			record := &kgo.Record{Topic: topic, Partition: partition, Value: []byte(value)}
			expected[key] = record
			records = append(records, record)
		}
		if err := source.ProduceSync(ctx, records...).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(partition int32, committed int64) {
		t.Helper()
		reader, err := kgo.NewClient(kgo.SeedBrokers(targetBroker), kgo.ConsumeTopics(raw),
			kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.MetadataMaxAge(5*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		seen := make(map[string]bool)
		total := 0
		for len(seen) < len(expected) && ctx.Err() == nil {
			fetches := reader.PollFetches(ctx)
			if errors := fetches.Errors(); len(errors) != 0 {
				t.Fatal(errors)
			}
			for _, record := range fetches.Records() {
				want, exists := expected[string(record.Key)]
				if !exists || string(record.Value) != string(want.Value) || record.Partition != want.Partition {
					t.Fatalf("unexpected identity/payload/partition: %q=%q in partition %d", record.Key, record.Value, record.Partition)
				}
				seen[string(record.Key)] = true
				total++
			}
		}
		if len(seen) != len(expected) {
			t.Fatalf("missing events: got %d unique, want %d: %v", len(seen), len(expected), ctx.Err())
		}
		for ctx.Err() == nil {
			got := sourceOffset(partition)
			if got == committed {
				break
			}
			if got > committed {
				t.Fatalf("partition %d source commit=%d exceeds %d", partition, got, committed)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if got := sourceOffset(partition); got != committed {
			t.Fatalf("partition %d source commit=%d, want %d", partition, got, committed)
		}
		t.Logf("Recovered %d unique source-tagged events (%d raw records; duplicates allowed), partition %d committed=%d",
			len(seen), total, partition, committed)
	}

	// A cluster-level grant would bypass a topic CREATE denial, so deny both.
	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeCluster, "kafka-cluster", kmsg.ACLOperationCreate, true)
	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeTopic, raw, kmsg.ACLOperationCreate, true)
	f.port = freePort(t)
	downConfig := fmt.Sprintf(`id=recovery-downstream
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=tcp
target=kafka
bootstrapServers=%s
sourceIdEnabled=true
rawTopicPrefix=raw
rawDefaultPartitions=1
tcpAckMode=20
tcpAckTimeoutMs=2000
logLevel=DEBUG
`, f.port, targetBroker)
	down := start(t, "downstream", downConfig)
	down.waitLog(t, "TCP listener started")
	port, stats := ackProxy(t, fmt.Sprintf("127.0.0.1:%d", f.port), false, proxyOptions{allowReconnect: true})
	awaitForwarded := func(key string) {
		t.Helper()
		for ctx.Err() == nil {
			stats.mu.Lock()
			_, sent := stats.pending[key]
			stats.mu.Unlock()
			if sent {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("upstream did not forward %s: %v", key, ctx.Err())
	}
	up := start(t, "upstream", fmt.Sprintf(`id=recovery-upstream
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=tcp
source=kafka
bootstrapServers=%s
topicPattern=^%s$
groupID=%s
sendingThreads=[{"now":0}]
sourceIdEnabled=true
sourceId=B
payloadSize=1400
eps=-1
tcpRetryInterval=20
tcpRetryTimes=1
tcpAckMode=20
tcpAckTimeoutMs=2000
logLevel=DEBUG
`, port, sourceBroker, topic, topic))
	produce(0, 0, 1)
	down.waitLog(t, "Cannot provision source raw topic "+raw)
	up.waitLog(t, "has no downstream confirmation")
	if got := sourceOffset(0); got > 0 || rawPartitions() != 0 {
		t.Fatalf("CREATE denial committed=%d or created the raw topic", got)
	}
	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeTopic, raw, kmsg.ACLOperationCreate, false)
	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeCluster, "kafka-cluster", kmsg.ACLOperationCreate, false)
	verify(0, 1)
	t.Log("Real Kafka CREATE denial: no raw topic or source commit; permission restoration recovered the retained event")

	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeTopic, raw, kmsg.ACLOperationWrite, true)
	produce(0, 1, 3)
	awaitForwarded(fmt.Sprintf("B_%s_0_1", topic))
	down.waitLog(t, "TOPIC_AUTHORIZATION_FAILED")
	time.Sleep(2200 * time.Millisecond)
	if got := sourceOffset(0); got != 1 {
		t.Fatalf("WRITE denial advanced source commit to %d", got)
	}
	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeTopic, raw, kmsg.ACLOperationWrite, false)
	verify(0, 4)
	t.Log("Real Kafka WRITE denial: source commit stayed at 1; permission restoration recovered all events")

	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeTopic, raw, kmsg.ACLOperationAlter, true)
	grow := kmsg.NewPtrCreatePartitionsRequest()
	grow.Topics = []kmsg.CreatePartitionsRequestTopic{{Topic: topic, Count: 4}}
	grown, err := grow.RequestWith(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(grown.Topics) != 1 || grown.Topics[0].ErrorCode != 0 {
		t.Fatalf("source growth failed: %+v", grown)
	}
	source.ForceMetadataRefresh()
	for {
		leader, _, err := source.PartitionLeader(topic, 3)
		if err == nil && leader >= 0 {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("source producer did not discover partition 3: %v", ctx.Err())
		}
		time.Sleep(25 * time.Millisecond)
	}
	produce(3, 0, 3)
	awaitForwarded(fmt.Sprintf("B_%s_3_0", topic))
	time.Sleep(2200 * time.Millisecond)
	if got := sourceOffset(3); got > 0 || rawPartitions() != 1 {
		t.Fatalf("ALTER denial committed partition 3=%d or expanded the raw topic", got)
	}
	recoveryACL(t, ctx, target, kmsg.ACLResourceTypeTopic, raw, kmsg.ACLOperationAlter, false)
	verify(3, 3)
	if count := rawPartitions(); count != 4 {
		t.Fatalf("raw partition count=%d, want 4", count)
	}
	t.Log("Real Kafka ALTER denial: no partition-3 source commit; restoration expanded raw topic 1 -> 4 and recovered events")

	brokerControl(t, "pause")
	produce(0, 4, 20)
	awaitForwarded(fmt.Sprintf("B_%s_0_4", topic))
	time.Sleep(2200 * time.Millisecond)
	if got := sourceOffset(0); got != 4 {
		t.Fatalf("target outage advanced source commit to %d", got)
	}
	if err := down.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-down.done:
	case <-time.After(10 * time.Second):
		t.Fatal("downstream did not stop after SIGKILL")
	}
	brokerControl(t, "resume")
	restarted := start(t, "downstream", downConfig)
	restarted.waitLog(t, "TCP listener started")
	verify(0, 24)
	if got := sourceOffset(3); got != 3 {
		t.Fatalf("partition 3 source commit changed to %d", got)
	}
	select {
	case <-up.done:
		t.Fatalf("original upstream exited: %v", up.err)
	default:
	}
	up.stop(t)
	restarted.stop(t)
	t.Log("Target Kafka outage plus downstream SIGKILL: same upstream recovered all 27 unique tagged events; no missing events")
}
