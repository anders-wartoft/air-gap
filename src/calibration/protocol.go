package calibration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"sitia.nu/airgap/src/internal/calibrationmeta"
)

// ProtocolVersion is the calibration control protocol version.
const ProtocolVersion = 1

// ErrTrialLost reports that the helper no longer knows the requested trial,
// for example after a new calibration session replaced it.
var ErrTrialLost = errors.New("calibration trial lost")

// RemoteError is an operation the helper performed and reported as failed,
// as opposed to a control connection failure.
type RemoteError struct{ Message string }

func (e *RemoteError) Error() string { return "calibration helper: " + e.Message }

// TrialSpec describes one downstream trial.
type TrialSpec struct {
	ID              string            `json:"id"`
	Run             string            `json:"run"`
	WireTopic       string            `json:"wireTopic"`
	SourceID        string            `json:"sourceId,omitempty"`
	Settings        map[string]string `json:"settings"`
	PayloadMinBytes int               `json:"payloadMinBytes"`
	PayloadMaxBytes int               `json:"payloadMaxBytes"`
	// Progress estimates the percentage of all calibration steps done when
	// this trial starts; without Timing, 0 also means unknown.
	Progress int          `json:"progress,omitempty"`
	Timing   *TrialTiming `json:"timing,omitempty"`
}

// TrialTiming is a snapshot of run-wide timing supplied by upstream.
type TrialTiming struct {
	Elapsed   time.Duration  `json:"elapsed"`
	Remaining *time.Duration `json:"remaining,omitempty"`
}

func (t TrialTiming) String() string {
	s := fmt.Sprintf("elapsed %s", t.Elapsed.Round(time.Second))
	if t.Remaining != nil {
		s += fmt.Sprintf(", ~%s left", t.Remaining.Round(time.Second))
	}
	return s
}

// Count is the number of verified synthetic records a trial received, and
// the time between the first and the last of them.
type Count struct {
	Records int64         `json:"records"`
	Elapsed time.Duration `json:"elapsed"`
}

// Request is one control message from the calibration client.
type Request struct {
	Op       string                     `json:"op"`
	Protocol int                        `json:"protocol,omitempty"`
	Session  string                     `json:"session,omitempty"`
	Options  map[string]json.RawMessage `json:"options,omitempty"`
	Trial    *TrialSpec                 `json:"trial,omitempty"`
	ID       string                     `json:"id,omitempty"`
}

// Response is the helper's reply to a Request.
type Response struct {
	OK          bool                       `json:"ok"`
	Error       string                     `json:"error,omitempty"`
	Lost        bool                       `json:"lost,omitempty"`
	Options     map[string]json.RawMessage `json:"options,omitempty"`
	Destination string                     `json:"destination,omitempty"`
	Partitions  int32                      `json:"partitions,omitempty"`
	Count       *Count                     `json:"count,omitempty"`
	Machine     calibrationmeta.Metadata   `json:"machine,omitempty"`
}

// RunningTrial is a downstream trial process started by a Launcher.
type RunningTrial interface {
	Destination() string
	Count() (Count, error)
	Stop() (Count, error)
}

// PartitionedTrial is implemented by trials that know how many partitions
// their destination topic has. Upstream sends synthetic records only to
// partitions that exist downstream.
type PartitionedTrial interface {
	Partitions() int32
}

// TrialInfo describes a started downstream trial.
type TrialInfo struct {
	Destination string
	// Partitions is the destination topic's partition count, or 0 if unknown.
	Partitions int32
}

// Launcher starts downstream trial processes for the helper.
type Launcher interface {
	Start(ctx context.Context, spec TrialSpec, options Options) (RunningTrial, error)
}

var trialSettingLimits = map[string][2]int{
	"batchSize":         {1, 512},
	"tcpAckMode":        {0, 65535},
	"tcpAckMaxInFlight": {1, 65535},
	"numWorkers":        {1, 1024},
}

// checkTrialSpec limits helper trials to the settings calibration varies.
func checkTrialSpec(spec TrialSpec, o Options) error {
	if !safeToken(spec.ID) || !safeToken(spec.Run) || !safeToken(spec.WireTopic) ||
		(spec.SourceID != "" && !safeToken(spec.SourceID)) {
		return errors.New("trial identifiers must be non-empty and contain no whitespace or separators")
	}
	if spec.PayloadMinBytes < minPayloadBytes || spec.PayloadMaxBytes > maxPayloadBytes ||
		spec.PayloadMinBytes > spec.PayloadMaxBytes {
		return errors.New("invalid trial payload sizes")
	}
	switch spec.Settings["transport"] {
	case "tcp", "udp":
	default:
		return fmt.Errorf("trial transport must be tcp or udp, not %q", spec.Settings["transport"])
	}
	for k, v := range spec.Settings {
		if k == "transport" {
			continue
		}
		limit, ok := trialSettingLimits[k]
		if !ok {
			return fmt.Errorf("trial setting %s is not calibrated", k)
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < limit[0] || n > limit[1] {
			return fmt.Errorf("trial setting %s=%q is outside %d..%d", k, v, limit[0], limit[1])
		}
	}
	return nil
}

func safeToken(s string) bool {
	return s != "" && len(s) <= 249 && !strings.ContainsAny(s, " \t\r\n=,#") && !strings.Contains(s, "..")
}
