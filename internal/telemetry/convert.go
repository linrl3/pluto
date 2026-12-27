package telemetry

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

const maxBatch = 8192

// The OTLP export requests and the corresponding data messages use the same
// repeated resource field on the wire. No RPC client is needed for HTTP.
func convert(b Batch, resource map[string]string, now time.Time) (string, proto.Message, error) {
	if (len(b.Metrics) == 0) == (len(b.Logs) == 0) {
		return "", nil, errors.New("provide either metrics or logs in each batch")
	}
	if len(b.Metrics)+len(b.Logs) > maxBatch {
		return "", nil, fmt.Errorf("batch exceeds %d records", maxBatch)
	}
	attrs, err := attributes(resource)
	if err != nil {
		return "", nil, fmt.Errorf("resource: %w", err)
	}
	res := &resourcepb.Resource{Attributes: attrs}
	scope := &commonpb.InstrumentationScope{Name: "github.com/linrl3/pluto"}
	observed := now.UnixNano()
	if observed <= 0 {
		return "", nil, errors.New("invalid observation time")
	}
	if len(b.Metrics) != 0 {
		series, err := metricSeries(b.Metrics, observed)
		if err != nil {
			return "", nil, err
		}
		return "metrics", &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: res, ScopeMetrics: []*metricspb.ScopeMetrics{{Scope: scope, Metrics: series}},
		}}}, nil
	}
	records := make([]*logspb.LogRecord, 0, len(b.Logs))
	for i, l := range b.Logs {
		record, err := logRecord(l, observed)
		if err != nil {
			return "", nil, fmt.Errorf("logs[%d]: %w", i, err)
		}
		records = append(records, record)
	}
	return "logs", &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: res, ScopeLogs: []*logspb.ScopeLogs{{Scope: scope, LogRecords: records}},
	}}}, nil
}

var metricName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\-/]{0,254}$`)

func metricSeries(metrics []Metric, observed int64) ([]*metricspb.Metric, error) {
	byName := make(map[string]*metricspb.Metric)
	var series []*metricspb.Metric
	for i, m := range metrics {
		if !metricName.MatchString(m.Name) {
			return nil, fmt.Errorf("metrics[%d]: invalid name", i)
		}
		if m.Kind != "" && m.Kind != "gauge" && m.Kind != "counter" {
			return nil, fmt.Errorf("metrics[%d]: kind must be gauge or counter", i)
		}
		point, err := numberPoint(m, observed)
		if err != nil {
			return nil, fmt.Errorf("metrics[%d]: %w", i, err)
		}
		entry := byName[m.Name]
		counter := m.Kind == "counter"
		if entry == nil {
			entry = &metricspb.Metric{Name: m.Name, Unit: m.Unit}
			if counter {
				entry.Data = &metricspb.Metric_Sum{Sum: &metricspb.Sum{
					AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
					IsMonotonic:            true,
				}}
			} else {
				entry.Data = &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{}}
			}
			byName[m.Name] = entry
			series = append(series, entry)
		} else if entry.Unit != m.Unit || (entry.GetSum() != nil) != counter {
			return nil, fmt.Errorf("metrics[%d]: conflicting unit or kind for the same metric", i)
		}
		if sum := entry.GetSum(); sum != nil {
			sum.DataPoints = append(sum.DataPoints, point)
		} else {
			gauge := entry.GetGauge()
			gauge.DataPoints = append(gauge.DataPoints, point)
		}
	}
	return series, nil
}

func numberPoint(m Metric, observed int64) (*metricspb.NumberDataPoint, error) {
	if m.TimeUnixNano == 0 {
		m.TimeUnixNano = observed
	}
	if m.StartTimeUnixNano < 0 || m.StartTimeUnixNano > m.TimeUnixNano {
		return nil, errors.New("invalid metric time range")
	}
	if m.Kind != "counter" && m.StartTimeUnixNano != 0 {
		return nil, errors.New("only counters accept startTimeUnixNano")
	}
	attrs, err := attributes(m.Attributes)
	if err != nil {
		return nil, err
	}
	p := &metricspb.NumberDataPoint{
		TimeUnixNano: uint64(m.TimeUnixNano), StartTimeUnixNano: uint64(m.StartTimeUnixNano), Attributes: attrs,
	}
	// Do not round integer counters through float64, even above 2^53.
	if strings.ContainsAny(m.Value.String(), ".eE") {
		n, err := m.Value.Float64()
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || (m.Kind == "counter" && n < 0) {
			return nil, errors.New("invalid numeric value")
		}
		p.Value = &metricspb.NumberDataPoint_AsDouble{AsDouble: n}
	} else {
		n, err := m.Value.Int64()
		if err != nil || (m.Kind == "counter" && n < 0) {
			return nil, errors.New("invalid integer value")
		}
		p.Value = &metricspb.NumberDataPoint_AsInt{AsInt: n}
	}
	return p, nil
}

var severityNumbers = map[string]logspb.SeverityNumber{
	"TRACE": logspb.SeverityNumber_SEVERITY_NUMBER_TRACE,
	"DEBUG": logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG,
	"INFO":  logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
	"WARN":  logspb.SeverityNumber_SEVERITY_NUMBER_WARN,
	"ERROR": logspb.SeverityNumber_SEVERITY_NUMBER_ERROR,
	"FATAL": logspb.SeverityNumber_SEVERITY_NUMBER_FATAL,
}

func logRecord(l Log, observed int64) (*logspb.LogRecord, error) {
	if l.Body == "" || l.TimeUnixNano < 0 {
		return nil, errors.New("invalid log body or timestamp")
	}
	if l.TimeUnixNano == 0 {
		l.TimeUnixNano = observed
	}
	if l.Severity == "" {
		l.Severity = "INFO"
	}
	severity := strings.ToUpper(l.Severity)
	n, ok := severityNumbers[severity]
	if !ok {
		return nil, errors.New("invalid log severity")
	}
	attrs, err := attributes(l.Attributes)
	if err != nil {
		return nil, err
	}
	return &logspb.LogRecord{
		TimeUnixNano: uint64(l.TimeUnixNano), ObservedTimeUnixNano: uint64(observed),
		SeverityText: severity, SeverityNumber: n, Body: stringValue(l.Body), Attributes: attrs,
	}, nil
}

func attributes(values map[string]string) ([]*commonpb.KeyValue, error) {
	if len(values) > 128 {
		return nil, errors.New("at most 128 attributes are allowed")
	}
	attrs := make([]*commonpb.KeyValue, 0, len(values))
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if strings.TrimSpace(k) == "" {
			return nil, errors.New("attribute keys cannot be empty")
		}
		attrs = append(attrs, &commonpb.KeyValue{Key: k, Value: stringValue(values[k])})
	}
	return attrs, nil
}

func stringValue(v string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}
}
