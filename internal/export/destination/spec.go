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
	MeteringStream = contract.CreateExportSinkRequestStreamsMetering
	FOCUSStream    = contract.CreateExportSinkRequestStreamsFocus
)

type Spec interface {
	transport(credential []byte, strict bool) (transport, error)
}

type Kind struct {
	Format Format
	Only   Stream
	Parse  func(provider Type, settings json.RawMessage) (Spec, error)
}

var kinds = map[Type][]Kind{
	contract.CreateExportSinkRequestTypeHttps: {
		{Format: contract.CreateExportSinkRequestFormatJson, Parse: parseJSONWebhook},
		{Format: contract.CreateExportSinkRequestFormatCloudevents, Only: MeteringStream, Parse: parseCloudEvents},
	},
	contract.CreateExportSinkRequestTypeOtlpLogs: {
		{Format: contract.CreateExportSinkRequestFormatOtlp, Parse: parseOTLPLogs},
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
		return Kind{}, problem.Invalid("type", "type must be https, otlp_logs, s3, gcs, azure_blob or stripe_meter")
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
