package calibration

import (
	"testing"
)

func TestPayloadRoundTrip(t *testing.T) {
	for _, seq := range []uint64{0, 1, 799, 1_000_000} {
		value := BuildPayload(nil, "run1", "t7", seq, 400, 1600)
		if n := len(value); n != PayloadLength(seq, 400, 1600) || n < 400 || n > 1600 {
			t.Fatalf("seq %d: length %d", seq, n)
		}
		got, mine, err := ParsePayload(value, "run1", "t7", 400, 1600)
		if err != nil || !mine || got != seq {
			t.Fatalf("seq %d: parsed %d mine=%v err=%v", seq, got, mine, err)
		}
	}
}

func TestParsePayloadIgnoresUnrelatedRecords(t *testing.T) {
	for _, value := range [][]byte{
		[]byte("ordinary production log line"),
		nil,
		BuildPayload(nil, "run1", "t8", 3, 400, 1600),
		BuildPayload(nil, "run2", "t7", 3, 400, 1600),
	} {
		if _, mine, err := ParsePayload(value, "run1", "t7", 400, 1600); mine || err != nil {
			t.Fatalf("unrelated record %q: mine=%v err=%v", value, mine, err)
		}
	}
}

func TestParsePayloadRejectsCorruptTrialRecords(t *testing.T) {
	value := BuildPayload(nil, "run1", "t7", 5, 400, 1600)
	corrupt := append([]byte(nil), value...)
	corrupt[len(corrupt)-1] ^= 0xff
	if _, mine, err := ParsePayload(corrupt, "run1", "t7", 400, 1600); !mine || err == nil {
		t.Fatalf("corrupt filler: mine=%v err=%v", mine, err)
	}
	if _, mine, err := ParsePayload(value[:len(value)-1], "run1", "t7", 400, 1600); !mine || err == nil {
		t.Fatalf("truncated record: mine=%v err=%v", mine, err)
	}
}
