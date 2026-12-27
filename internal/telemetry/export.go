package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

const (
	exportTimeout = 10 * time.Second
	maxResponse   = 64 << 10
)

var (
	errInvalidResponse  = errors.New("invalid OTLP response")
	errPartialRejection = errors.New("OTLP receiver rejected records")
)

func export(ctx context.Context, client *http.Client, endpoint, protocol, authorization, signal string, data proto.Message) error {
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()

	// MetricsData and LogsData have the same wire format as their export requests.
	var body []byte
	var err error
	var contentType string
	switch protocol {
	case "", "http/protobuf":
		contentType = "application/x-protobuf"
		body, err = proto.Marshal(data)
	case "http/json":
		contentType = "application/json"
		body, err = protojson.MarshalOptions{UseEnumNumbers: true}.Marshal(data)
	default:
		return errors.New("unsupported OTLP protocol")
	}
	if err != nil {
		return errors.New("cannot encode OTLP request")
	}

	url := strings.TrimRight(endpoint, "/") + "/v1/" + signal
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return errors.New("invalid OTLP request")
		}
		req.Header.Set("Content-Type", contentType)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}

		retry, after, err := sendOTLP(client, req)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !retry || attempt == 2 {
			return err
		}

		base := (100 * time.Millisecond) << attempt
		delay := max(base+rand.N(base), retryAfter(after))
		if deadline, _ := ctx.Deadline(); time.Until(deadline) <= delay {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func retryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		return time.Duration(min(seconds, uint64(exportTimeout/time.Second))) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return time.Until(date)
	}
	return 0
}

// Keep collector URLs, response text and transport diagnostics out of plugin errors.
func sendOTLP(client *http.Client, req *http.Request) (retry bool, after string, err error) {
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil {
			return false, "", errors.New("OTLP redirect refused")
		}
		return true, "", errors.New("OTLP connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case 408, 429, 502, 503, 504:
			retry = true
		}
		return retry, resp.Header.Get("Retry-After"), fmt.Errorf("OTLP receiver returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return true, "", errors.New("cannot read OTLP response")
	}
	if len(body) > maxResponse {
		return false, "", errors.New("OTLP response too large")
	}
	// Some collectors omit Content-Type on an empty protobuf success.
	if len(body) > 0 || resp.Header.Get("Content-Type") != "" {
		media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if err != nil || media != req.Header.Get("Content-Type") {
			return false, "", errInvalidResponse
		}
	}
	if req.Header.Get("Content-Type") == "application/json" {
		return false, "", checkJSONResponse(body)
	}
	return false, "", checkProtoResponse(body, false)
}

func checkJSONResponse(body []byte) error {
	var result *struct {
		PartialSuccess struct {
			Points json.Number `json:"rejectedDataPoints"`
			Logs   json.Number `json:"rejectedLogRecords"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(body, &result) != nil || result == nil {
		return errInvalidResponse
	}
	for _, value := range []json.Number{result.PartialSuccess.Points, result.PartialSuccess.Logs} {
		if value != "" {
			count, err := value.Int64()
			if err != nil {
				return errInvalidResponse
			}
			if count != 0 {
				return errPartialRejection
			}
		}
	}
	return nil
}

// Both export responses use field 1 for partial_success and field 1 within it
// for the rejected count. A warning without rejections is a successful export.
func checkProtoResponse(body []byte, partial bool) error {
	for len(body) > 0 {
		num, typ, n := protowire.ConsumeTag(body)
		if n < 0 {
			return errInvalidResponse
		}
		body = body[n:]
		switch {
		case num != 1:
			n = protowire.ConsumeFieldValue(num, typ, body)
		case partial && typ == protowire.VarintType:
			var count uint64
			count, n = protowire.ConsumeVarint(body)
			if count != 0 {
				return errPartialRejection
			}
		case !partial && typ == protowire.BytesType:
			var message []byte
			message, n = protowire.ConsumeBytes(body)
			if err := checkProtoResponse(message, true); err != nil {
				return err
			}
		default:
			return errInvalidResponse
		}
		if n < 0 {
			return errInvalidResponse
		}
		body = body[n:]
	}
	return nil
}
