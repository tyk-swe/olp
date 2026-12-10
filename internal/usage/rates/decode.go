package rates

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// DecodePriceRowJSON decodes a PostgreSQL to_jsonb(olp.prices) or
// to_jsonb(olp.rate_card_prices) document into a Price without float64 loss.
func DecodePriceRowJSON(raw []byte) (Price, error) {
	row, err := rewriteObject(raw, priceRowField)
	if err != nil {
		return Price{}, fmt.Errorf("decode price row: %w", err)
	}
	var price Price
	if err := json.Unmarshal(row, &price); err != nil {
		return Price{}, fmt.Errorf("decode price row: %w", err)
	}
	price.Currency = strings.TrimSpace(price.Currency)
	if len(price.Tiers) == 0 {
		price.Tiers = nil
	}
	if price.Windows != nil && price.Windows.Periods == nil {
		price.Windows.Periods = []PriceWindowPeriod{}
	}
	return price, nil
}

func priceRowField(key string, value json.RawMessage) (json.RawMessage, error) {
	switch key {
	case "tool_calls", "container_per_session":
		var fees map[string]json.RawMessage
		if err := json.Unmarshal(value, &fees); err != nil {
			return nil, err
		}
		if len(fees) == 0 {
			return json.RawMessage("null"), nil
		}
		for name, fee := range fees {
			fees[name] = quoteDecimal(fee)
		}
		return json.Marshal(fees)
	case "tiers":
		return rewriteObjects(value, func(key string, rate json.RawMessage) (json.RawMessage, error) {
			if key == "above_input_tokens" {
				return rate, nil
			}
			return quoteDecimal(rate), nil
		})
	case "windows":
		return rewriteObject(value, func(key string, field json.RawMessage) (json.RawMessage, error) {
			if key != "periods" {
				return field, nil
			}
			return rewriteObjects(field, func(key string, period json.RawMessage) (json.RawMessage, error) {
				if key != "multiplier" {
					return period, nil
				}
				return quoteDecimal(period), nil
			})
		})
	case "training_per_million", "storage_per_gib_day", "cache_storage_per_million_token_hour",
		"unit_price", "per_request", "batch_multiplier", "input_per_million", "cached_input_per_million",
		"cache_write_input_per_million", "cache_write_5m_input_per_million", "cache_write_1h_input_per_million",
		"output_per_million", "audio_input_per_million", "cached_audio_input_per_million", "audio_output_per_million",
		"image_input_per_million", "cached_image_input_per_million", "image_output_per_million":
		return quoteDecimal(value), nil
	default:
		return value, nil
	}
}

func quoteDecimal(value json.RawMessage) json.RawMessage {
	if value[0] != '-' && (value[0] < '0' || value[0] > '9') {
		return value
	}
	quoted := make(json.RawMessage, len(value)+2)
	quoted[0], quoted[len(quoted)-1] = '"', '"'
	copy(quoted[1:], value)
	return quoted
}

type rowFieldDecoder func(string, json.RawMessage) (json.RawMessage, error)

func rewriteObject(raw json.RawMessage, decode rowFieldDecoder) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for key, value := range fields {
		decoded, err := decode(strings.ToLower(key), value)
		if err != nil {
			return nil, err
		}
		fields[key] = decoded
	}
	return json.Marshal(fields)
}

func rewriteObjects(raw json.RawMessage, decode rowFieldDecoder) (json.RawMessage, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	for i, row := range rows {
		decoded, err := rewriteObject(row, decode)
		if err != nil {
			return nil, err
		}
		rows[i] = decoded
	}
	return json.Marshal(rows)
}

const PriceRowColumns = `p.provider_kind, p.vendor_id, p.model, p.operation,
 p.input_per_million::text, p.cached_input_per_million::text, p.cache_write_input_per_million::text,
 p.cache_write_5m_input_per_million::text, p.cache_write_1h_input_per_million::text,
 p.output_per_million::text, p.audio_input_per_million::text, p.cached_audio_input_per_million::text,
 p.audio_output_per_million::text, p.image_input_per_million::text, p.cached_image_input_per_million::text,
 p.image_output_per_million::text, p.unit_price::text, p.per_request::text, p.batch_multiplier::text,
 p.tool_calls::text, p.tiers::text, p.windows::text, btrim(p.currency),
 p.training_per_million::text, p.storage_per_gib_day::text, p.cache_storage_per_million_token_hour::text,
 p.container_per_session::text`

type RowScanner interface {
	Scan(dest ...any) error
}

func ScanPriceRow(row RowScanner, label string, prefix ...any) (*Price, error) {
	var p Price
	var kind, model, operation, currency *string
	var toolCalls, tiers, windows, containerSessions *string
	if err := row.Scan(append(prefix, &p.ProviderID, &kind, &p.VendorID, &model, &operation,
		&p.InputPerMillion, &p.CachedInputPerMillion, &p.CacheWriteInputPerMillion,
		&p.CacheWrite5MInputPerMillion, &p.CacheWrite1HInputPerMillion,
		&p.OutputPerMillion, &p.AudioInputPerMillion, &p.CachedAudioInputPerMillion,
		&p.AudioOutputPerMillion, &p.ImageInputPerMillion, &p.CachedImageInputPerMillion,
		&p.ImageOutputPerMillion, &p.UnitPrice, &p.PerRequest, &p.BatchMultiplier,
		&toolCalls, &tiers, &windows, &currency, &p.TrainingPerMillion, &p.StoragePerGiBDay,
		&p.CacheStoragePerMillionTokenHour, &containerSessions)...); err != nil {
		return nil, err
	}
	if err := DecodeContainerRates(&p, containerSessions); err != nil {
		return nil, err
	}
	if err := UnmarshalPriceComponents(&p, toolCalls, tiers, windows, label); err != nil {
		return nil, err
	}
	if kind == nil {
		return nil, nil
	}
	if model == nil || operation == nil || currency == nil {
		return nil, errors.New("stored price is invalid")
	}
	p.ProviderKind, p.Model, p.Operation, p.Currency = *kind, *model, *operation, *currency
	return &p, nil
}
