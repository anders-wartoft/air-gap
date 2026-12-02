package tcpack

import (
	"bytes"
	"testing"
)

func TestACKWireRejectsCorruptionAndUnsupportedVersions(t *testing.T) {
	frame, err := Encode(Message{Version: Version, Kind: "ack", IDs: []string{"133742_topic_0_20"}})
	if err != nil {
		t.Fatal(err)
	}
	message, err := Read(bytes.NewReader(frame))
	if err != nil || len(message.IDs) != 1 || message.IDs[0] != "133742_topic_0_20" {
		t.Fatalf("round trip: %+v %v", message, err)
	}
	frame[len(frame)-1] ^= 1
	if _, err := Decode(frame); err == nil {
		t.Fatal("corrupted ACK was accepted")
	}
	if _, err := Encode(Message{Version: Version + 1, Kind: "ack", IDs: []string{"topic_0_0"}}); err == nil {
		t.Fatal("unsupported ACK version was accepted")
	}
}
