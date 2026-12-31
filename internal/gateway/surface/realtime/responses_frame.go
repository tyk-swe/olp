package realtime

import (
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
)

func parseObject(data []byte) (oif.Value, bool) {
	doc, err := ingress.ParseObjectRequest(data, oif.Limits{MaxBytes: maxFrameBytes, AllowDuplicateKeys: true})
	if err != nil || doc.Root().Kind() != oif.Object {
		return oif.Value{}, false
	}
	return doc.Root(), true
}

func member(object oif.Value, name string) (oif.Value, bool) {
	var value oif.Value
	found := false
	for _, m := range object.Members() {
		if strings.EqualFold(m.Name, name) {
			if found {
				return oif.Value{}, true
			}
			value, found = m.Value, true
		}
	}
	return value, found
}

func stringField(object oif.Value, name string) (string, bool) {
	value, present := member(object, name)
	if !present || value.Kind() == oif.Null {
		return "", true
	}
	return value.Chars()
}

func optionalObject(parent oif.Value, name string) (oif.Value, bool, bool) {
	value, present := member(parent, name)
	if !present || value.Kind() == oif.Null {
		return oif.Value{}, false, true
	}
	return value, true, value.Kind() == oif.Object
}

func optionalCount(parent oif.Value, name string) (*int64, bool) {
	value, present := member(parent, name)
	if !present || value.Kind() == oif.Null {
		return nil, true
	}
	count, ok := wire.Count(value)
	if !ok {
		return nil, false
	}
	return &count, true
}

type responseUsage struct {
	InputTokens   *int64         `json:"input_tokens"`
	OutputTokens  *int64         `json:"output_tokens"`
	InputDetails  *inputDetails  `json:"input_token_details"`
	OutputDetails *outputDetails `json:"output_token_details"`
}

type inputDetails struct {
	CachedTokens  *int64         `json:"cached_tokens"`
	AudioTokens   *int64         `json:"audio_tokens"`
	ImageTokens   *int64         `json:"image_tokens"`
	CachedDetails *cachedDetails `json:"cached_tokens_details"`
}

type cachedDetails struct {
	AudioTokens *int64 `json:"audio_tokens"`
	ImageTokens *int64 `json:"image_tokens"`
}

type outputDetails struct {
	AudioTokens *int64 `json:"audio_tokens"`
}

type responseBody struct {
	ID     string         `json:"id"`
	Status string         `json:"status"`
	Usage  *responseUsage `json:"usage"`
}

type errorBody struct {
	Code    string `json:"code"`
	EventID string `json:"event_id"`
}

type frame struct {
	Type       string        `json:"type"`
	ResponseID string        `json:"response_id"`
	Response   *responseBody `json:"response"`
	Error      *errorBody    `json:"error"`
}

func decodeStrict(data []byte) (frame, bool) {
	root, valid := parseObject(data)
	if !valid {
		return frame{}, false
	}
	eventType, validType := stringField(root, "type")
	responseID, validID := stringField(root, "response_id")
	response, validResponse := decodeResponse(root)
	var errBody *errorBody
	validError := true
	if eventType == "error" {
		errBody, validError = decodeError(root)
	}
	return frame{Type: eventType, ResponseID: responseID, Response: response, Error: errBody},
		validType && validID && validResponse && validError
}

func decodeError(root oif.Value) (*errorBody, bool) {
	errObj, present, valid := optionalObject(root, "error")
	if !present || !valid {
		return nil, valid
	}
	code, validCode := stringField(errObj, "code")
	eventID, validEventID := stringField(errObj, "event_id")
	return &errorBody{Code: code, EventID: eventID}, validCode && validEventID
}

func decodeResponse(root oif.Value) (*responseBody, bool) {
	response, present, valid := optionalObject(root, "response")
	if !present || !valid {
		return nil, valid
	}
	id, validID := stringField(response, "id")
	status, validStatus := stringField(response, "status")
	usage, validUsage := decodeUsage(response)
	return &responseBody{ID: id, Status: status, Usage: usage}, validID && validStatus && validUsage
}

func decodeUsage(response oif.Value) (*responseUsage, bool) {
	usage, present, valid := optionalObject(response, "usage")
	if !present || !valid {
		return nil, valid
	}
	input, validInput := optionalCount(usage, "input_tokens")
	output, validOutput := optionalCount(usage, "output_tokens")
	inputShares, validInputShares := decodeInputDetails(usage)
	outputShares, validOutputShares := decodeOutputDetails(usage)
	return &responseUsage{InputTokens: input, OutputTokens: output, InputDetails: inputShares, OutputDetails: outputShares},
		validInput && validOutput && validInputShares && validOutputShares
}

func decodeInputDetails(usage oif.Value) (*inputDetails, bool) {
	details, present, valid := optionalObject(usage, "input_token_details")
	if !present || !valid {
		return nil, valid
	}
	cachedTokens, validCached := optionalCount(details, "cached_tokens")
	audio, validAudio := optionalCount(details, "audio_tokens")
	image, validImage := optionalCount(details, "image_tokens")
	cached, validShares := decodeCachedDetails(details)
	return &inputDetails{CachedTokens: cachedTokens, AudioTokens: audio, ImageTokens: image, CachedDetails: cached},
		validCached && validAudio && validImage && validShares
}

func decodeCachedDetails(details oif.Value) (*cachedDetails, bool) {
	cached, present, valid := optionalObject(details, "cached_tokens_details")
	if !present || !valid {
		return nil, valid
	}
	audio, validAudio := optionalCount(cached, "audio_tokens")
	image, validImage := optionalCount(cached, "image_tokens")
	return &cachedDetails{AudioTokens: audio, ImageTokens: image}, validAudio && validImage
}

func decodeOutputDetails(usage oif.Value) (*outputDetails, bool) {
	details, present, valid := optionalObject(usage, "output_token_details")
	if !present || !valid {
		return nil, valid
	}
	audio, validAudio := optionalCount(details, "audio_tokens")
	return &outputDetails{AudioTokens: audio}, validAudio
}
