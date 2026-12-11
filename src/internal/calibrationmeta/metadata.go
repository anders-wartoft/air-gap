package calibrationmeta

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Metadata contains informational calibration provenance, never tuning values.
type Metadata map[string]any

// Parse accepts grouped machine metadata and older flat string metadata.
func Parse(raw []byte) (Metadata, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("meta must be an object")
	}
	meta := Metadata{}
	for key, value := range fields {
		switch key {
		case "upstream", "downstream", "runner":
			var machine map[string]json.RawMessage
			if err := json.Unmarshal(value, &machine); err != nil || machine == nil {
				return nil, fmt.Errorf("meta.%s must be a machine object", key)
			}
			info := Metadata{}
			for name, raw := range machine {
				if name == "cores" || name == "ramBytes" {
					var number json.Number
					if len(raw) == 0 || raw[0] == '"' || bytes.Equal(raw, []byte("null")) {
						return nil, fmt.Errorf("meta.%s.%s must be a positive integer", key, name)
					}
					if err := json.Unmarshal(raw, &number); err != nil {
						return nil, fmt.Errorf("meta.%s.%s must be a positive integer", key, name)
					}
					n, err := number.Int64()
					if err != nil || n <= 0 {
						return nil, fmt.Errorf("meta.%s.%s must be a positive integer", key, name)
					}
					info[name] = number
				} else {
					var text *string
					if err := json.Unmarshal(raw, &text); err != nil || text == nil {
						return nil, fmt.Errorf("meta.%s.%s must be a string", key, name)
					}
					info[name] = *text
				}
			}
			meta[key] = info
		default:
			var text *string
			if err := json.Unmarshal(value, &text); err != nil || text == nil {
				return nil, fmt.Errorf("meta.%s must be a string", key)
			}
			meta[key] = *text
		}
	}
	return meta, nil
}

// Clone prevents checkpoints and callers from sharing mutable machine maps.
func (meta Metadata) Clone() Metadata {
	if meta == nil {
		return nil
	}
	copy := Metadata{}
	for key, value := range meta {
		if machine, ok := value.(Metadata); ok {
			copy[key] = machine.Clone()
		} else {
			copy[key] = value
		}
	}
	return copy
}
