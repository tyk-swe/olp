package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

// Cancel invokes the upstream provider cancellation endpoint for the given
// batch adapter and returns the raw provider response body.
func (r Readers) Cancel(ctx context.Context, adapter connectors.BatchAdapter, settlement batches.Settlement, target Target) ([]byte, error) {
	if settlement.UpstreamID == "" {
		return nil, errors.New("batch upstream identity is unavailable")
	}
	var path string
	switch adapter {
	case connectors.BatchOpenAI, connectors.BatchTogether, connectors.BatchMistral, connectors.BatchGeminiManaged:
		path = JobsPath(adapter, settlement.UpstreamID, true)
	case connectors.BatchAnthropic:
		path = "messages/batches/" + url.PathEscape(settlement.UpstreamID) + "/cancel"
	case connectors.BatchGemini:
		path = "batches/" + url.PathEscape(settlement.UpstreamID) + ":cancel"
	case connectors.BatchVertex:
		path = "batchPredictionJobs/" + url.PathEscape(settlement.UpstreamID) + ":cancel"
	case connectors.BatchBedrock:
		path = "model-invocation-job/" + url.PathEscape(settlement.UpstreamID) + "/stop"
	default:
		return nil, fmt.Errorf("batch adapter %q does not support cancellation", adapter)
	}
	endpoint, err := r.transport.resourceURL(target, path, nil)
	if err != nil {
		return nil, err
	}
	payload := []byte(`{}`)
	status, body, err := r.transport.call(ctx, target, http.MethodPost, endpoint, payload, r.transport.provider(target, target.Config, payload), objectLimit)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("provider batch cancel returned HTTP %d", status)
	}
	return body, nil
}

// StreamFile opens an upstream JSONL file (input, output, or error) and passes
// its bounded stream to consume.
func (r Readers) StreamFile(ctx context.Context, adapter connectors.BatchAdapter, target Target, fileID string, consume func(io.Reader) error) error {
	if fileID == "" || len(fileID) > 512 || strings.ContainsAny(fileID, "/\\?#\x00") {
		return errors.New("provider batch file identifier is invalid")
	}
	var path string
	switch adapter {
	case connectors.BatchOpenAI, connectors.BatchTogether, connectors.BatchMistral:
		path = "files/" + url.PathEscape(fileID) + "/content"
	case connectors.BatchAnthropic:
		path = "messages/batches/" + url.PathEscape(fileID) + "/results"
	case connectors.BatchGemini, connectors.BatchGeminiManaged:
		path = fileID + ":download"
	default:
		return fmt.Errorf("batch adapter %q does not support direct file streaming", adapter)
	}
	endpoint, err := r.transport.resourceURL(target, path, nil)
	if err != nil {
		return err
	}
	_, err = stream(ctx, r.transport, target, endpoint, r.transport.provider(target, target.Config, nil), batches.MaxBatchBytes,
		func(body io.Reader, _ int64) (struct{}, int64, error) {
			return struct{}{}, 0, consume(body)
		})
	return err
}

// UploadRetryFile uploads a filtered JSONL retry input file to the upstream
// provider and returns the newly assigned upstream file ID.
func (r Readers) UploadRetryFile(ctx context.Context, adapter connectors.BatchAdapter, target Target, filename string, content []byte) (string, error) {
	if len(content) == 0 {
		return "", errors.New("retry input file is empty")
	}
	var path, purpose string
	switch adapter {
	case connectors.BatchOpenAI, connectors.BatchMistral:
		path, purpose = "files", "batch"
	case connectors.BatchTogether:
		path, purpose = "files/upload", "batch-api"
	default:
		return "", fmt.Errorf("batch adapter %q does not support file-based retry upload", adapter)
	}
	endpoint, err := r.transport.resourceURL(target, path, nil)
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("purpose", purpose); err != nil {
		return "", err
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(content); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	payload := body.Bytes()
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.User != nil {
		return "", errors.New("provider resource address is invalid")
	}
	scope := *parsed
	scope.RawQuery, scope.Fragment, scope.RawFragment, scope.ForceQuery = "", "", "", false
	if _, err := r.transport.egress.ValidateEndpoint(scope.String()); err != nil {
		return "", errors.New("provider resource address is outside egress policy")
	}
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "olp/batch-retry")
	if err := r.transport.provider(target, target.Config, payload)(requestCtx, req); err != nil {
		return "", errors.New("provider batch credential could not be applied")
	}
	resp, err := target.Client.Do(req)
	if err != nil {
		return "", errors.New("provider batch retry file upload failed")
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := readLimited(resp.Body, objectLimit)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("provider batch retry file upload returned HTTP %d", resp.StatusCode)
	}
	var uploaded struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(respBody, &uploaded) != nil || uploaded.ID == "" {
		return "", errors.New("provider returned a malformed file upload object")
	}
	return uploaded.ID, nil
}

// SubmitRetryBatch submits a new upstream batch job referencing the uploaded
// retry input file ID and returns the decoded Snapshot.
func (r Readers) SubmitRetryBatch(ctx context.Context, adapter connectors.BatchAdapter, target Target, inputFileID, endpointPath, completionWindow string) (Snapshot, error) {
	if completionWindow == "" {
		completionWindow = "24h"
	}
	var path string
	var payload []byte
	var err error
	switch adapter {
	case connectors.BatchOpenAI:
		path = "batches"
		payload, err = json.Marshal(map[string]any{
			"input_file_id":     inputFileID,
			"endpoint":          endpointPath,
			"completion_window": completionWindow,
		})
	case connectors.BatchTogether:
		path = "batches"
		payload, err = json.Marshal(map[string]any{
			"input_file_id": inputFileID,
			"endpoint":      endpointPath,
		})
	case connectors.BatchMistral:
		path = "batch/jobs"
		payload, err = json.Marshal(map[string]any{
			"input_files": []string{inputFileID},
			"endpoint":    endpointPath,
			"model":       target.Config.Model(target.Model),
		})
	default:
		return Snapshot{}, fmt.Errorf("batch adapter %q does not support retry submission", adapter)
	}
	if err != nil {
		return Snapshot{}, err
	}
	fullURL, err := r.transport.resourceURL(target, path, nil)
	if err != nil {
		return Snapshot{}, err
	}
	status, body, err := r.transport.call(ctx, target, http.MethodPost, fullURL, payload, r.transport.provider(target, target.Config, payload), objectLimit)
	if err != nil {
		return Snapshot{}, err
	}
	if status < 200 || status >= 300 {
		return Snapshot{}, fmt.Errorf("provider batch retry create returned HTTP %d", status)
	}
	switch adapter {
	case connectors.BatchOpenAI:
		return decodeOpenAIBatch(body)
	default:
		return decodeManagedSnapshot(adapter, body)
	}
}

// ExtractFailedCustomIDs streams an error JSONL file line by line (bounded by
// batches.MaxLineBytes) and returns the set of failed custom_id values.
func ExtractFailedCustomIDs(r io.Reader, maxBytes int64) (map[string]struct{}, error) {
	if maxBytes <= 0 {
		maxBytes = batches.MaxBatchBytes
	}
	reader := bufio.NewReaderSize(r, 64<<10)
	failed := make(map[string]struct{})
	var total int64
	for {
		raw, ok, err := readLine(reader)
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		total += int64(len(raw))
		if total > maxBytes {
			return nil, batches.ErrBatchTooLarge
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		if id := extractLineCustomID(trimmed); id != "" {
			failed[id] = struct{}{}
		}
	}
	return failed, nil
}

// FilterInputLinesByCustomID streams the original batch input JSONL line by
// line (bounded by batches.MaxLineBytes) and writes only the lines whose
// custom_id is present in failedIDs to out. Returns the number of matched lines.
func FilterInputLinesByCustomID(in io.Reader, out io.Writer, failedIDs map[string]struct{}, maxBytes int64) (int64, error) {
	if maxBytes <= 0 {
		maxBytes = batches.MaxBatchBytes
	}
	reader := bufio.NewReaderSize(in, 64<<10)
	var total, matched int64
	for {
		raw, ok, err := readLine(reader)
		if err != nil {
			return matched, err
		}
		if !ok {
			break
		}
		total += int64(len(raw))
		if total > maxBytes {
			return matched, batches.ErrBatchTooLarge
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		id := extractLineCustomID(trimmed)
		if _, want := failedIDs[id]; !want {
			continue
		}
		if _, err := out.Write(trimmed); err != nil {
			return matched, err
		}
		if _, err := out.Write([]byte{'\n'}); err != nil {
			return matched, err
		}
		matched++
	}
	return matched, nil
}

func extractLineCustomID(line []byte) string {
	var envelope struct {
		CustomID string `json:"custom_id"`
		Key      string `json:"key"`
		RecordID string `json:"recordId"`
	}
	if json.Unmarshal(line, &envelope) != nil {
		return ""
	}
	if envelope.CustomID != "" {
		return envelope.CustomID
	}
	if envelope.Key != "" {
		return envelope.Key
	}
	return envelope.RecordID
}
