// Package telemetry receives plugin observations and exports them over OTLP/HTTP.
package telemetry

import (
	"bytes"
	"encoding/json"
	"io"
)

// Batch is the local JSON payload. Each request carries a single signal.
type Batch struct {
	Metrics []Metric `json:"metrics,omitempty"`
	Logs    []Log    `json:"logs,omitempty"`
}

// Metric holds a gauge or a cumulative monotonic counter.
type Metric struct {
	Name              string            `json:"name"`
	Unit              string            `json:"unit,omitempty"`
	Kind              string            `json:"kind,omitempty"`
	Value             json.Number       `json:"value"`
	Attributes        map[string]string `json:"attributes,omitempty"`
	StartTimeUnixNano int64             `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      int64             `json:"timeUnixNano,omitempty"`
}

type Log struct {
	Body         string            `json:"body"`
	Severity     string            `json:"severity,omitempty"`
	Attributes   map[string]string `json:"attributes,omitempty"`
	TimeUnixNano int64             `json:"timeUnixNano,omitempty"`
}

// Decode one signal at a time and enforce the record limit before allocating
// a full slice. Even a small request could contain hundreds of thousands of {}.
func decodeBatch(body []byte) (Batch, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	take := func(delim json.Delim) bool {
		token, err := dec.Token()
		return err == nil && token == delim
	}
	var b Batch
	if !take('{') {
		return b, false
	}
	signal, err := dec.Token()
	if err != nil || (signal != "metrics" && signal != "logs") || !take('[') {
		return b, false
	}
	for dec.More() {
		if len(b.Metrics)+len(b.Logs) >= maxBatch {
			return b, false
		}
		if signal == "metrics" {
			var point Metric
			if dec.Decode(&point) != nil {
				return b, false
			}
			b.Metrics = append(b.Metrics, point)
		} else {
			var record Log
			if dec.Decode(&record) != nil {
				return b, false
			}
			b.Logs = append(b.Logs, record)
		}
	}
	if !take(']') || !take('}') {
		return b, false
	}
	_, err = dec.Token()
	return b, err == io.EOF
}
