package httpwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func acceptJSONContentType(r *http.Request) error {
	raw := strings.TrimSpace(r.Header.Get("Content-Type"))
	if raw == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return problem.Fail(415, "unsupported_media_type", "Send a JSON request.")
	}
	if mediaType == "application/json" || mediaType == "text/json" || mediaType == "text/plain" ||
		strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json") {
		return nil
	}
	return problem.Fail(415, "unsupported_media_type", "Send a JSON request.")
}

func readJSONBody(r *http.Request, limit int64) ([]byte, error) {
	if err := acceptJSONContentType(r); err != nil {
		return nil, err
	}
	defer func() { _ = r.Body.Close() }()
	data, err := readBounded(r.Body, limit, false)
	if err != nil {
		return nil, problem.Fail(400, "invalid_json", "The request body could not be read within the size limit.")
	}
	return data, nil
}

func DecodeJSONBounded(r *http.Request, destination any, limit int64) error {
	data, err := readJSONBody(r, limit)
	if err != nil {
		return err
	}
	document, err := oif.ParseJSON(data, oif.Limits{MaxBytes: int(limit), MaxDepth: 128, MaxNodes: 1 << 20, AllowDuplicateKeys: true})
	if err != nil || document.Root().Kind() != oif.Object {
		return problem.Fail(400, "invalid_json", "The request body must be one valid JSON object within its structural limits.")
	}
	if err := json.Unmarshal(data, destination); err != nil {
		return jsonProblem(err)
	}
	return nil
}

func DecodeJSON(r *http.Request, v any) error {
	if err := acceptJSONContentType(r); err != nil {
		return err
	}
	d := json.NewDecoder(r.Body)
	if err := d.Decode(v); err != nil {
		return jsonProblem(err)
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return problem.Fail(400, "invalid_json", "Send one JSON document.")
	}
	return nil
}

func NormalizeJSON(raw []byte) ([]byte, error) {
	var value any
	if err := oif.DecodeStrictUseNumber(raw, &value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func DecodeUnique(r *http.Request, destination any, limit int64) error {
	data, err := readJSONBody(r, limit)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, destination); err != nil {
		return jsonProblem(err)
	}
	return nil
}

func jsonProblem(err error) error {
	if mismatch, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		if mismatch.Field != "" {
			return problem.Fail(400, "invalid_json", fmt.Sprintf("Field %s expects %s.", mismatch.Field, mismatch.Type))
		}
		return problem.Fail(400, "invalid_json", fmt.Sprintf("Expected %s.", mismatch.Type))
	}
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		return problem.Fail(400, "invalid_json", fmt.Sprintf("Invalid JSON syntax at byte %d.", syntax.Offset))
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return problem.Fail(400, "invalid_json", "Expected a complete JSON document.")
	}
	return problem.Fail(400, "invalid_json", "The request body is not valid for this operation.")
}
