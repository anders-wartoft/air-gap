package calibration

import (
	"bytes"
	"fmt"
	"strconv"
)

// payloadMagic starts every synthetic calibration record.
const payloadMagic = "AIRGAPCAL1 "

// PayloadLength is the length of the synthetic record with sequence seq.
func PayloadLength(seq uint64, minBytes, maxBytes int) int {
	return minBytes + int(seq%uint64(maxBytes-minBytes+1))
}

func payloadHeader(dst []byte, run, trial string, seq uint64) []byte {
	dst = append(dst, payloadMagic...)
	dst = append(dst, run...)
	dst = append(dst, ' ')
	dst = append(dst, trial...)
	dst = append(dst, ' ')
	dst = strconv.AppendUint(dst, seq, 10)
	return append(dst, ' ')
}

// BuildPayload appends a synthetic record identifying run, trial and seq,
// padded with verifiable filler to PayloadLength.
func BuildPayload(dst []byte, run, trial string, seq uint64, minBytes, maxBytes int) []byte {
	start := len(dst)
	dst = payloadHeader(dst, run, trial, seq)
	total := PayloadLength(seq, minBytes, maxBytes)
	for i := 0; len(dst)-start < total; i++ {
		dst = append(dst, byte('a'+(seq+uint64(i))%26))
	}
	return dst
}

// ParsePayload returns the sequence number of a record from this run and
// trial. Records from other sources are not the trial's (mine is false);
// a damaged record of the trial is reported as an error.
func ParsePayload(v []byte, run, trial string, minBytes, maxBytes int) (seq uint64, mine bool, err error) {
	prefix := payloadHeader(nil, run, trial, 0)
	prefix = prefix[:len(prefix)-2] // without the sequence number and space
	if !bytes.HasPrefix(v, prefix) {
		return 0, false, nil
	}
	rest := v[len(prefix):]
	end := bytes.IndexByte(rest, ' ')
	if end <= 0 {
		return 0, true, fmt.Errorf("calibration record without a sequence number")
	}
	seq, err = strconv.ParseUint(string(rest[:end]), 10, 64)
	if err != nil {
		return 0, true, fmt.Errorf("calibration record with an invalid sequence number")
	}
	if want := PayloadLength(seq, minBytes, maxBytes); len(v) != want {
		return seq, true, fmt.Errorf("calibration record %d has %d bytes, want %d", seq, len(v), want)
	}
	filler := rest[end+1:]
	for i, b := range filler {
		if b != byte('a'+(seq+uint64(i))%26) {
			return seq, true, fmt.Errorf("calibration record %d is corrupt at byte %d", seq, len(v)-len(filler)+i)
		}
	}
	return seq, true, nil
}
