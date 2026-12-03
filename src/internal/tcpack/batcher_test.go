package tcpack

import (
	"net"
	"testing"
	"time"
)

func TestACKBatcherEmitsOnlyAfterKafkaConfirmation(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	s := testSettings()
	written := make(chan []string, 1)
	batcher := NewBatcher(conn, s, func(ids []string) error {
		if err := Write(conn, Message{Version: Version, Kind: "ack", IDs: ids}, s.Timeout()); err != nil {
			return err
		}
		written <- append([]string(nil), ids...)
		return nil
	}, func(error) {})
	defer batcher.Close()
	if err := peer.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(peer); err == nil {
		t.Fatal("batcher acknowledged an event without a Kafka result")
	}
	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := batcher.Complete("topic_0_0", nil); err != nil {
		t.Fatal(err)
	}
	reply, err := Read(peer)
	if err != nil || reply.Kind != "ack" || len(reply.IDs) != 1 || reply.IDs[0] != "topic_0_0" {
		t.Fatalf("partial batch reply=%+v error=%v", reply, err)
	}
	select {
	case <-written:
	case <-time.After(time.Second):
		t.Fatal("written ACK did not release its in-flight slot")
	}
}
