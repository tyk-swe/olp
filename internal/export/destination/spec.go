package destination

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type Type = contract.CreateExportSinkRequestType
type Format = contract.CreateExportSinkRequestFormat
type Stream = contract.CreateExportSinkRequestStreams

const (
	RequestsStream           = contract.CreateExportSinkRequestStreamsRequests
	AttemptsStream           = contract.CreateExportSinkRequestStreamsAttempts
	GuardrailDecisionsStream = contract.CreateExportSinkRequestStreamsGuardrailDecisions
	TraceSpansStream         = contract.CreateExportSinkRequestStreamsTraceSpans
	MeteringStream           = contract.CreateExportSinkRequestStreamsMetering
	FOCUSStream              = contract.CreateExportSinkRequestStreamsFocus
)

type Spec interface {
	transport(credential []byte, strict bool) (transport, error)
}

type Kind struct {
	Format  Format
	Only    Stream
	Allowed []Stream
	Parse   func(provider Type, settings json.RawMessage) (Spec, error)
}

var traceStreams = []Stream{
	RequestsStream,
	AttemptsStream,
	GuardrailDecisionsStream,
	TraceSpansStream,
}

var kinds = map[Type][]Kind{
	contract.CreateExportSinkRequestTypeHttps: {
		{Format: contract.CreateExportSinkRequestFormatJson, Parse: parseJSONWebhook},
		{Format: contract.CreateExportSinkRequestFormatCloudevents, Only: MeteringStream, Parse: parseCloudEvents},
	},
	contract.CreateExportSinkRequestTypeOtlpLogs: {
		{Format: contract.CreateExportSinkRequestFormatOtlp, Parse: parseOTLPLogs},
	},
	contract.CreateExportSinkRequestTypeOtlpTraces: {
		{Format: contract.CreateExportSinkRequestFormatOtlp, Allowed: traceStreams, Parse: parseOTLPTraces},
	},
	contract.CreateExportSinkRequestTypeS3:        objectKinds,
	contract.CreateExportSinkRequestTypeGcs:       objectKinds,
	contract.CreateExportSinkRequestTypeAzureBlob: objectKinds,
	contract.CreateExportSinkRequestTypeStripeMeter: {
		{Format: contract.CreateExportSinkRequestFormatStripe, Only: MeteringStream, Parse: parseStripeMeter},
	},
}

var objectKinds = []Kind{
	{Format: contract.CreateExportSinkRequestFormatJsonl, Parse: parseObjects},
	{Format: contract.CreateExportSinkRequestFormatCsvGzip, Only: FOCUSStream, Parse: parseFOCUS},
}

func Lookup(sinkType Type, format Format) (Kind, error) {
	formats, ok := kinds[sinkType]
	if !ok {
		return Kind{}, problem.Invalid("type", "type must be https, otlp_logs, otlp_traces, s3, gcs, azure_blob or stripe_meter")
	}
	i := slices.IndexFunc(formats, func(k Kind) bool { return k.Format == format })
	if i < 0 {
		names := make([]string, len(formats))
		for j, k := range formats {
			names[j] = string(k.Format)
		}
		return Kind{}, problem.Invalid("format", fmt.Sprintf("%s sinks support format %s", sinkType, strings.Join(names, " or ")))
	}
	return formats[i], nil
}

func (k Kind) ValidateStreams(streams []Stream) error {
	if len(streams) < 1 || len(streams) > 6 {
		return problem.Invalid("streams", "streams must contain from 1 to 6 entries")
	}
	seen := map[Stream]bool{}
	for _, stream := range streams {
		if !stream.Valid() || seen[stream] {
			return problem.Invalid("streams", "streams must contain distinct supported entries")
		}
		seen[stream] = true
	}
	switch {
	case k.Only == MeteringStream && (len(streams) != 1 || streams[0] != MeteringStream):
		return problem.Invalid("streams", fmt.Sprintf("%s sinks carry only the metering stream", k.Format))
	case k.Only == FOCUSStream && (len(streams) != 1 || streams[0] != FOCUSStream):
		return problem.Invalid("streams", "csv_gzip sinks carry only the focus stream")
	case len(k.Allowed) > 0:
		for _, stream := range streams {
			if !slices.Contains(k.Allowed, stream) {
				names := make([]string, len(k.Allowed))
				for i, allowed := range k.Allowed {
					names[i] = string(allowed)
				}
				return problem.Invalid("streams", fmt.Sprintf("otlp_traces sinks support only %s streams", strings.Join(names, ", ")))
			}
		}
	case k.Only != FOCUSStream && seen[FOCUSStream]:
		return problem.Invalid("streams", "the focus stream requires a csv_gzip object sink")
	}
	return nil
}

func ParseSpec(sinkType Type, format Format, settings json.RawMessage) (Spec, error) {
	k, err := Lookup(sinkType, format)
	if err != nil {
		return nil, err
	}
	return k.Parse(sinkType, settings)
}

func ValidateRecord(spec Spec, record Record) error {
	switch spec := spec.(type) {
	case StripeMeterSpec:
		_, err := spec.reading(record)
		return err
	case cloudEventsSpec:
		if _, err := readEnvelope(record); err != nil {
			return sendError("endpoint", err)
		}
	}
	return nil
}

func decodeSettings(format Format, raw json.RawMessage, into any, accepted ...string) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		return problem.Invalid("settings", "settings must be a JSON object")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return problem.Invalid("settings", "settings must be a single JSON object")
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(accepted, field) {
			return problem.Invalid("settings", fmt.Sprintf("%s sinks do not accept settings.%s", format, field))
		}
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return problem.Invalid("settings", "settings must be a JSON object")
	}
	return nil
}
