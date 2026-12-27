package telemetry

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestConvertMetrics(t *testing.T) {
	const payload = `{"metrics":[
		{"name":"disk.bytes","kind":"counter","unit":"By","value":9007199254740993,
		 "attributes":{"device":"sda"},"timeUnixNano":40,"startTimeUnixNano":12},
		{"name":"temperature","value":-3.25},
		{"name":"disk.bytes","kind":"counter","unit":"By","value":1,"attributes":{"device":"sdb"}},
		{"name":"temperature","kind":"gauge","value":1.5e1}
	]}`
	var b Batch
	if err := json.Unmarshal([]byte(payload), &b); err != nil {
		t.Fatal(err)
	}
	signal, data, err := convert(b, map[string]string{"host.name": "node"}, time.Unix(0, 50))
	if err != nil || signal != "metrics" {
		t.Fatalf("signal = %q, err = %v", signal, err)
	}
	wire, err := proto.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var decoded metricspb.MetricsData
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	rm := decoded.ResourceMetrics[0]
	attr := rm.Resource.Attributes[0]
	sm := rm.ScopeMetrics[0]
	if attr.Key != "host.name" || attr.Value.GetStringValue() != "node" || sm.Scope.Name != "github.com/linrl3/pluto" {
		t.Fatal("missing host or instrumentation scope")
	}
	if len(sm.Metrics) != 2 || sm.Metrics[0].Name != "disk.bytes" || sm.Metrics[0].Unit != "By" || sm.Metrics[1].Name != "temperature" {
		t.Fatalf("unexpected metric groups %v", sm.Metrics)
	}
	sum := sm.Metrics[0].GetSum()
	if !sum.GetIsMonotonic() || sum.AggregationTemporality != metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE || len(sum.DataPoints) != 2 {
		t.Fatalf("unexpected counter %v", sum)
	}
	first, second := sum.DataPoints[0], sum.DataPoints[1]
	if first.GetAsInt() != 9007199254740993 || first.TimeUnixNano != 40 || first.StartTimeUnixNano != 12 || first.Attributes[0].Value.GetStringValue() != "sda" {
		t.Fatalf("unexpected first point %v", first)
	}
	if second.TimeUnixNano != 50 || second.StartTimeUnixNano != 0 || second.GetAsInt() != 1 {
		t.Fatalf("unexpected second point %v", second)
	}
	points := sm.Metrics[1].GetGauge().GetDataPoints()
	if len(points) != 2 || points[0].GetAsDouble() != -3.25 || points[1].GetAsDouble() != 15 {
		t.Fatalf("unexpected gauge points %v", points)
	}
}

func TestConvertLogs(t *testing.T) {
	b := Batch{Logs: []Log{
		{Body: "early", Severity: "warn", TimeUnixNano: 25, Attributes: map[string]string{"source": "script"}},
		{Body: "current"},
	}}
	signal, data, err := convert(b, map[string]string{"pluto.plugin": "reader"}, time.Unix(0, 50))
	if err != nil || signal != "logs" {
		t.Fatalf("signal = %q, err = %v", signal, err)
	}
	rl := data.(*logspb.LogsData).ResourceLogs[0]
	sl := rl.ScopeLogs[0]
	if rl.Resource.Attributes[0].Value.GetStringValue() != "reader" || sl.Scope.Name != "github.com/linrl3/pluto" || len(sl.LogRecords) != 2 {
		t.Fatalf("unexpected resource logs %v", rl)
	}
	first, second := sl.LogRecords[0], sl.LogRecords[1]
	if first.Body.GetStringValue() != "early" || first.SeverityText != "WARN" || first.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_WARN ||
		first.TimeUnixNano != 25 || first.ObservedTimeUnixNano != 50 || first.Attributes[0].Value.GetStringValue() != "script" {
		t.Fatalf("unexpected explicit log fields %v", first)
	}
	if second.TimeUnixNano != 50 || second.ObservedTimeUnixNano != 50 || second.SeverityText != "INFO" || second.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_INFO {
		t.Fatalf("unexpected log defaults %v", second)
	}
}

func TestConvertRejectsInvalidBatches(t *testing.T) {
	attrs := map[string]string{}
	for i := range 129 {
		attrs[strconv.Itoa(i)] = "private"
	}
	metric := func(ms ...Metric) Batch { return Batch{Metrics: ms} }
	logs := func(l Log) Batch { return Batch{Logs: []Log{l}} }
	valid := Metric{Name: "private", Value: "1"}
	for name, b := range map[string]Batch{
		"empty":                    {},
		"mixed":                    {Metrics: []Metric{valid}, Logs: []Log{{Body: "private"}}},
		"missing name":             metric(Metric{Value: "0"}),
		"invalid name":             metric(Metric{Name: "private space", Value: "1"}),
		"missing value":            metric(Metric{Name: "private"}),
		"nan":                      metric(Metric{Name: "private", Value: "NaN"}),
		"infinity":                 metric(Metric{Name: "private", Value: "Inf"}),
		"float overflow":           metric(Metric{Name: "private", Value: "1e999"}),
		"integer overflow":         metric(Metric{Name: "private", Value: "9223372036854775808"}),
		"unknown kind":             metric(Metric{Name: "private", Value: "1", Kind: "private"}),
		"negative counter":         metric(Metric{Name: "private", Value: "-1", Kind: "counter"}),
		"negative decimal counter": metric(Metric{Name: "private", Value: "-0.5", Kind: "counter"}),
		"gauge start":              metric(Metric{Name: "private", Value: "1", StartTimeUnixNano: 1}),
		"negative time":            metric(Metric{Name: "private", Value: "1", TimeUnixNano: -1}),
		"negative start":           metric(Metric{Name: "private", Value: "1", Kind: "counter", StartTimeUnixNano: -1}),
		"start after end":          metric(Metric{Name: "private", Value: "1", Kind: "counter", StartTimeUnixNano: 51}),
		"unit conflict":            metric(valid, Metric{Name: "private", Value: "1", Unit: "s"}),
		"kind conflict":            metric(valid, Metric{Name: "private", Value: "1", Kind: "counter"}),
		"blank key":                metric(Metric{Name: "private", Value: "1", Attributes: map[string]string{" ": "private"}}),
		"too many attributes":      logs(Log{Body: "private", Attributes: attrs}),
		"missing body":             logs(Log{}),
		"unknown severity":         logs(Log{Body: "private", Severity: "private"}),
		"negative log time":        logs(Log{Body: "private", TimeUnixNano: -1}),
	} {
		t.Run(name, func(t *testing.T) {
			signal, data, err := convert(b, nil, time.Unix(0, 50))
			if err == nil || signal != "" || data != nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("expected atomic rejection without input values, got signal %q, data %T, err %v", signal, data, err)
			}
		})
	}
}

func TestConvertBatchLimit(t *testing.T) {
	b := Batch{Logs: make([]Log, 8192)}
	for i := range b.Logs {
		b.Logs[i].Body = "ok"
	}
	if _, _, err := convert(b, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	b.Logs = append(b.Logs, Log{Body: "extra"})
	if _, _, err := convert(b, nil, time.Now()); err == nil {
		t.Fatal("accepted more than 8192 records")
	}
}
