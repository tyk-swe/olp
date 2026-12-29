package gemini

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/jsonstr"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	managedbatch "github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

type batchInput struct {
	Source       oif.Document
	Body         []byte
	Upstream     []byte
	Expected     *int64
	Keys         []string
	LocalFileID  string
	UpstreamFile string
	DisplayName  *string
}

func validateBatch(body []byte, slug string) (batchInput, *fault.Error) {
	doc, parseErr := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(body)})
	if parseErr != nil || doc.Root().Kind() != oif.Object {
		return batchInput{}, fault.InvalidRequest("invalid_request", "The request must contain a batch object.", nil)
	}
	batch, present := doc.Root().Lookup("batch")
	if !present || batch.Kind() != oif.Object {
		return batchInput{}, fault.InvalidRequest("invalid_request", "batch must be an object.", nil)
	}
	displayName, err := batchDisplayName(batch)
	if err != nil {
		return batchInput{}, err
	}
	source, err := batchSource(batch)
	if err != nil {
		return batchInput{}, err
	}
	localFileID, upstreamFile, err := sourceFile(source)
	if err != nil {
		return batchInput{}, err
	}
	keys, expected, err := sourceKeys(source, slug)
	if err != nil {
		return batchInput{}, err
	}
	return batchInput{
		Source: doc, Body: body, Upstream: upstreamBatch(displayName, source, upstreamFile, keys), Expected: expected, Keys: keys,
		LocalFileID: localFileID, UpstreamFile: upstreamFile, DisplayName: displayName,
	}, nil
}

func batchDisplayName(batch oif.Value) (*string, *fault.Error) {
	raw, present, err := aliased(batch, "display_name", "displayName")
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "The batch display name is invalid.", nil)
	}
	name, err := readDisplayName(raw.Bytes(), present)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "displayName must be a string no longer than 512 bytes.", nil)
	}
	return name, nil
}

func batchSource(batch oif.Value) (oif.Member, *fault.Error) {
	input, present, err := aliased(batch, "input_config", "inputConfig")
	if err != nil || !present {
		return oif.Member{}, fault.InvalidRequest("invalid_request", "The batch must contain exactly one input_config.", nil)
	}
	if input.Kind() != oif.Object {
		return oif.Member{}, fault.InvalidRequest("invalid_request", "input_config must be an object.", nil)
	}
	member := input.MemberAt(0)
	if input.Len() != 1 || !inlineSource(member) && !fileSource(member) {
		return oif.Member{}, fault.InvalidRequest("invalid_request", "input_config must contain requests or one file name.", nil)
	}
	return member, nil
}

func inlineSource(source oif.Member) bool {
	return source.Name == "requests"
}

func fileSource(source oif.Member) bool {
	return source.Name == "file_name" || source.Name == "fileName"
}

func sourceFile(source oif.Member) (string, string, *fault.Error) {
	if !fileSource(source) {
		return "", "", nil
	}
	var name string
	if json.Unmarshal([]byte(source.Value.Raw()), &name) != nil {
		return "", "", fault.InvalidRequest("invalid_request", "The input file name is invalid.", nil)
	}
	localID, ok := strings.CutPrefix(name, "files/")
	if !ok || !gemini.ValidFileID(localID) {
		return "", "", fault.InvalidRequest("invalid_request", "The input file name must identify a local Gemini file.", nil)
	}
	return localID, name, nil
}

func sourceKeys(source oif.Member, slug string) ([]string, *int64, *fault.Error) {
	if !inlineSource(source) {
		return nil, nil, nil
	}
	wrapper := source.Value
	if wrapper.Kind() != oif.Object || wrapper.Len() != 1 || wrapper.MemberAt(0).Name != "requests" {
		return nil, nil, fault.InvalidRequest("invalid_request", "input_config.requests must contain only requests.", nil)
	}
	list := wrapper.MemberAt(0).Value
	if list.Kind() != oif.Array || list.Len() < 1 || list.Len() > 100000 {
		return nil, nil, fault.InvalidRequest("invalid_request", "A Gemini batch must contain between 1 and 100000 requests.", nil)
	}
	seen := make(map[string]struct{}, list.Len())
	keys := make([]string, 0, list.Len())
	for index := range list.Len() {
		item := list.Elem(index)
		key, err := itemKey(item, slug, index)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := seen[key]; exists {
			return nil, nil, fault.InvalidRequest("invalid_request", "metadata.key values must be unique.", nil)
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	count := int64(len(keys))
	return keys, &count, nil
}

func itemKey(item oif.Value, slug string, index int) (string, *fault.Error) {
	if item.Kind() != oif.Object {
		return "", fault.InvalidRequest("invalid_request", "Each inline batch item must be an object containing request.", nil)
	}
	request, requestPresent := item.Lookup("request")
	metadata, metadataPresent := item.Lookup("metadata")
	if !requestPresent || metadataPresent && metadata.Kind() != oif.Object {
		return "", fault.InvalidRequest("invalid_request", "Each inline batch item requires request and may include a metadata object.", nil)
	}
	if err := validateItem(request, slug); err != nil {
		return "", err
	}
	keyValue, present := metadata.Lookup("key")
	if !present {
		return fmt.Sprintf("item-%d", index), nil
	}
	key, valid := keyValue.Text()
	if !valid || key == "" || len(key) > 128 {
		return "", fault.InvalidRequest("invalid_request", "metadata.key must be a non-empty string of at most 128 bytes.", nil)
	}
	return key, nil
}

func upstreamBatch(displayName *string, source oif.Member, upstreamFile string, keys []string) []byte {
	list, _ := source.Value.Lookup("requests")
	out := make([]byte, 0, len(list.Raw())+len(keys)*32+128)
	out = append(out, `{"batch":{`...)
	if displayName != nil {
		out = append(out, `"displayName":`...)
		out = jsonstr.Append(out, *displayName)
		out = append(out, ',')
	}
	out = append(out, `"inputConfig":{`...)
	if !inlineSource(source) {
		out = append(out, `"fileName":`...)
		out = jsonstr.Append(out, upstreamFile)
		return append(out, `}}}`...)
	}
	out = append(out, `"requests":{"requests":[`...)
	for i, key := range keys {
		if i > 0 {
			out = append(out, ',')
		}
		out = appendBatchItem(out, list.Elem(i), key)
	}
	return append(out, `]}}}}`...)
}

// Preserve caller JSON verbatim except for inserting the generated key. Bounds
// refer to the normalized OIF source, which may differ from the HTTP body.
func appendBatchItem(out []byte, item oif.Value, key string) []byte {
	metadata, present := item.Lookup("metadata")
	if _, exists := metadata.Lookup("key"); exists {
		return append(out, item.Raw()...)
	}
	raw := item.Raw()
	at := len(raw) - 1
	if present {
		start, _ := item.Bounds()
		_, end := metadata.Bounds()
		at = end - start - 1
	}
	out = append(out, raw[:at]...)
	if !present {
		out = append(out, `,"metadata":{`...)
	} else if metadata.Len() != 0 {
		out = append(out, ',')
	}
	out = append(out, `"key":`...)
	out = jsonstr.Append(out, key)
	if !present {
		out = append(out, '}')
	}
	return append(out, raw[at:]...)
}

func validateItem(request oif.Value, slug string) *fault.Error {
	if request.Kind() != oif.Object {
		return fault.InvalidRequest("invalid_request", "A batch request must be an object.", nil)
	}
	if err := protocols.ValidateGeminiValue(wire.Gemini, request, slug); err != nil {
		return fault.InvalidRequest("invalid_request", "A batch request is not a valid Gemini GenerateContent request.", nil)
	}
	if managedbatch.GeminiBatchHasFileReference(request) {
		return fault.InvalidRequest("unsupported_parameter", "Gemini batches do not support unbound file or cached-content references.", nil)
	}
	return nil
}

func qualifyJSONL(input io.Reader, slug string, digest func(string) ([]byte, bool)) (managedbatch.Manifest, error) {
	manifest := managedbatch.Manifest{Adapter: managedbatch.GeminiNativeManifest, LineOperation: wire.LineGeneration}
	seen := map[[32]byte]struct{}{}
	hash := sha256.New()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), batches.MaxLineBytes+2)
	for scanner.Scan() {
		if len(scanner.Bytes()) > batches.MaxLineBytes {
			return managedbatch.Manifest{}, batches.ErrLineTooLarge
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if manifest.LineCount >= 100000 {
			return managedbatch.Manifest{}, errors.New("Gemini batch input exceeds its request limit")
		}
		document, err := oif.ParseJSON(line, oif.Limits{AllowDuplicateKeys: true, MaxBytes: batches.MaxLineBytes})
		if err != nil || document.Root().Kind() != oif.Object {
			return managedbatch.Manifest{}, errors.New("invalid Gemini batch JSONL item")
		}
		keyValue, ok := document.Root().Lookup("key")
		key, valid := keyValue.Text()
		if !ok || !valid || key == "" || len(key) > 128 {
			return managedbatch.Manifest{}, errors.New("invalid Gemini batch item key")
		}
		request, present := document.Root().Lookup("request")
		if !present {
			return managedbatch.Manifest{}, errors.New("Gemini batch item has no request")
		}
		if err := validateItem(request, slug); err != nil {
			return managedbatch.Manifest{}, err
		}
		identity, ok := digest(key)
		if !ok || len(identity) != 32 {
			return managedbatch.Manifest{}, errors.New("Gemini batch identity is unavailable")
		}
		var identityKey [32]byte
		copy(identityKey[:], identity)
		if _, duplicate := seen[identityKey]; duplicate {
			return managedbatch.Manifest{}, errors.New("duplicate Gemini batch item key")
		}
		seen[identityKey] = struct{}{}
		hash.Write(identity)
		manifest.LineCount++
	}
	if scanner.Err() != nil {
		return managedbatch.Manifest{}, scanner.Err()
	}
	if manifest.LineCount == 0 {
		return managedbatch.Manifest{}, errors.New("Gemini batch input is empty")
	}
	manifest.ManifestDigest = hex.EncodeToString(hash.Sum(nil))
	return manifest, nil
}

func aliased(object oif.Value, snake, camel string) (oif.Value, bool, error) {
	left, leftOK := object.Lookup(snake)
	right, rightOK := object.Lookup(camel)
	if leftOK && rightOK {
		return oif.Value{}, false, errors.New("duplicate alias")
	}
	if leftOK {
		return left, true, nil
	}
	if rightOK {
		return right, true, nil
	}
	return oif.Value{}, false, nil
}

func readDisplayName(raw json.RawMessage, present bool) (*string, error) {
	if !present {
		return nil, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	if len(value) > 512 {
		return nil, errors.New("display name exceeds 512 bytes")
	}
	return &value, nil
}

func rewriteInputFile(body []byte, upstreamName string) ([]byte, error) {
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil {
		return nil, managedbatch.ErrGeminiBatchFidelity
	}
	var batch map[string]json.RawMessage
	if json.Unmarshal(root["batch"], &batch) != nil {
		return nil, managedbatch.ErrGeminiBatchFidelity
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(batch["inputConfig"], &input) != nil {
		return nil, managedbatch.ErrGeminiBatchFidelity
	}
	input["fileName"] = kernel.MustJSON(upstreamName)
	batch["inputConfig"] = kernel.MustJSON(input)
	root["batch"] = kernel.MustJSON(batch)
	return json.Marshal(root)
}
