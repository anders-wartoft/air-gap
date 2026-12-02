package downstream

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/protocol"
)

func sourceTopicKafkaSetup(t *testing.T) (context.Context, *kgo.Client, string) {
	t.Helper()
	broker := os.Getenv("AIRGAP_TOPIC_TEST_BROKER")
	if broker == "" {
		t.Skip("run with tests/env/test-source-topic-provisioning.sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	admin, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("sourceIdEnabled=true\nrawTopicPrefix=raw\nrawDefaultPartitions=2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	conf, err := readConfigurationFile(path, defaultConfiguration(), false)
	if err != nil {
		t.Fatal(err)
	}
	conf.bootstrapServers = broker
	conf.clientID = "source-topic-test"
	savedConfig, savedWriter := config, kafkaWriter
	t.Cleanup(func() { config, kafkaWriter = savedConfig, savedWriter })
	SetConfig(conf)
	kafkaWriter = NewKafkaAdapter()
	if err := connectToKafka(ctx, conf); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kafka.CloseProducer)
	return ctx, admin, broker
}

func TestSourceIdentityKafkaToUDPToKafkaAndResend(t *testing.T) {
	upstreamBinary, resendBinary := os.Getenv("AIRGAP_UPSTREAM_TEST_BINARY"), os.Getenv("AIRGAP_RESEND_TEST_BINARY")
	if upstreamBinary == "" || resendBinary == "" {
		t.Skip("run with tests/env/test-source-topic-provisioning.sh")
	}
	ctx, admin, broker := sourceTopicKafkaSetup(t)
	listener, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	receiverDone := make(chan struct{})
	go func() {
		defer close(receiverDone)
		buffer := make([]byte, 65535)
		for {
			n, _, err := listener.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			handleUdpMessage(buffer[:n])
			kafka.FlushCache()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-receiverDone
	})
	input := fmt.Sprintf("source-e2e-%d", time.Now().UnixNano())
	rawTopics := []string{"raw-133742-" + input, "raw-987654-" + input}
	t.Cleanup(func() {
		req := kmsg.NewPtrDeleteTopicsRequest()
		req.TopicNames = append([]string{input}, rawTopics...)
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := req.RequestWith(cleanupCtx, admin); err != nil {
			t.Errorf("delete source e2e topics: %v", err)
		}
	})
	dir := t.TempDir()
	common := fmt.Sprintf("nic=lo\ntargetIP=127.0.0.1\ntargetPort=%d\nbootstrapServers=%s\npayloadSize=1400\nsourceIdEnabled=true\n",
		listener.LocalAddr().(*net.UDPAddr).Port, broker)
	for _, source := range []string{"133742", "987654"} {
		path, logPath := filepath.Join(dir, source+".properties"), filepath.Join(dir, source+".log")
		properties := common + fmt.Sprintf("id=e2e-%s\nsource=kafka\nsourceId=%s\ntopicPattern=^%s$\ngroupID=%s-%s\nlostEventDirectory=\n",
			source, source, input, input, source)
		if err := os.WriteFile(path, []byte(properties), 0600); err != nil {
			t.Fatal(err)
		}
		log, err := os.Create(logPath)
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, upstreamBinary, path)
		command.Stdout, command.Stderr = log, log
		if err := command.Start(); err != nil {
			log.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() {
			command.Process.Kill()
			command.Wait()
			log.Close()
			if t.Failed() {
				data, _ := os.ReadFile(logPath)
				t.Logf("upstream %s:\n%s", source, data)
			}
		})
		for {
			data, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "Starting upstream franz-go consumer") {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("upstream startup not confirmed: %s", data)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	create := kmsg.NewPtrCreateTopicsRequest()
	create.Topics = []kmsg.CreateTopicsRequestTopic{{Topic: input, NumPartitions: 1, ReplicationFactor: 1}}
	response, err := create.RequestWith(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Topics) != 1 || response.Topics[0].ErrorCode != 0 {
		t.Fatalf("create e2e input: %+v", response.Topics)
	}
	if err := admin.ProduceSync(ctx, &kgo.Record{Topic: input, Value: []byte("event")}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	consumer, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{
		rawTopics[0]: {0: kgo.NewOffset().AtStart()}, rawTopics[1]: {0: kgo.NewOffset().AtStart()},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	counts := make(map[string]int)
	readUntil := func(first, second int) {
		t.Helper()
		for counts[rawTopics[0]] < first || counts[rawTopics[1]] < second {
			fetches := consumer.PollFetches(ctx)
			if err := fetches.Err(); err != nil {
				t.Fatal(err)
			}
			fetches.EachRecord(func(record *kgo.Record) {
				source := strings.TrimSuffix(strings.TrimPrefix(record.Topic, "raw-"), "-"+input)
				if string(record.Key) != source+"_"+input+"_0_0" || string(record.Value) != "event" {
					t.Errorf("unexpected source event: topic=%s key=%s value=%s", record.Topic, record.Key, record.Value)
				}
				counts[record.Topic]++
			})
		}
	}
	readUntil(1, 1)
	bundle := filepath.Join(dir, "gaps.json")
	if err := os.WriteFile(bundle, []byte(fmt.Sprintf(`{"type":"all","results":[
				{"topic":"133742_%s","partition":0,"gaps":[[0,0]]},
				{"topic":"987654_%s","partition":0,"gaps":[[0,0]]}]}`, input, input)), 0600); err != nil {
		t.Fatal(err)
	}
	resendConfig := filepath.Join(dir, "resend.properties")
	if err := os.WriteFile(resendConfig, []byte(common+"sourceId=133742\nresendFileName="+bundle+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, resendBinary, resendConfig)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("resend failed: %v\n%s", err, output)
	}
	readUntil(2, 1)
	if counts[rawTopics[0]] != 2 || counts[rawTopics[1]] != 1 {
		t.Fatalf("unexpected source replay counts: %v", counts)
	}
}
func TestSourceTopicProvisioningWithKafka(t *testing.T) {
	ctx, admin, broker := sourceTopicKafkaSetup(t)
	source := fmt.Sprintf("source%d", time.Now().UnixNano())
	topic := "raw-" + source + "-transfer"
	t.Cleanup(func() {
		req := kmsg.NewPtrDeleteTopicsRequest()
		req.TopicNames = []string{topic}
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := req.RequestWith(cleanupCtx, admin); err != nil {
			t.Errorf("delete test topic: %v", err)
		}
	})
	metadata := func() (int, error) {
		req := kmsg.NewPtrMetadataRequest()
		req.Topics = []kmsg.MetadataRequestTopic{{Topic: &topic}}
		resp, err := req.RequestWith(ctx, admin)
		if err != nil || len(resp.Topics) != 1 {
			return 0, fmt.Errorf("metadata: %v", err)
		}
		if resp.Topics[0].ErrorCode != 0 {
			return 0, fmt.Errorf("metadata error %d", resp.Topics[0].ErrorCode)
		}
		return len(resp.Topics[0].Partitions), nil
	}
	send := func(partition int) {
		id := fmt.Sprintf("%s_transfer_%d_1", source, partition)
		packets, err := protocol.FormatMessageChecked(protocol.TYPE_CLEARTEXT, id, []byte("event"), 1500)
		if err != nil {
			t.Fatal(err)
		}
		for _, packet := range packets {
			handleUdpMessage(packet)
		}
		kafka.FlushCache()
	}

	send(0)
	if count, err := metadata(); err != nil || count != 2 {
		t.Fatalf("new raw topic partitions=%d, err=%v; want 2", count, err)
	}
	send(4)
	if count, err := metadata(); err != nil || count != 5 {
		t.Fatalf("expanded raw topic partitions=%d, err=%v; want 5", count, err)
	}
	consumer, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{
		topic: {0: kgo.NewOffset().AtStart(), 4: kgo.NewOffset().AtStart()},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	received := make(map[string]bool)
	for len(received) < 2 && ctx.Err() == nil {
		fetches := consumer.PollFetches(ctx)
		for _, failure := range fetches.Errors() {
			t.Errorf("consume %s partition %d: %v", failure.Topic, failure.Partition, failure.Err)
		}
		fetches.EachRecord(func(record *kgo.Record) {
			if string(record.Value) == "event" {
				received[string(record.Key)] = true
			}
		})
	}
	for _, partition := range []int{0, 4} {
		id := fmt.Sprintf("%s_transfer_%d_1", source, partition)
		if !received[id] {
			t.Errorf("missing produced record %s", id)
		}
	}
}
