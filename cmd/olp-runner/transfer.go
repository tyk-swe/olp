package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

const runnerAPI = "/code-runners/v1/"

func request(ctx context.Context, target, token string, payload []byte, limit int64) ([]byte, error) {
	method := http.MethodGet
	if payload != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("invalid runner URL")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{
		Timeout:       2 * time.Minute,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("runner request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("runner request returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("invalid or oversized runner response")
	}
	return data, nil
}

func download(ctx context.Context, server, raw, token string) ([]byte, error) {
	base, err := url.Parse(server)
	if err != nil {
		return nil, errors.New("invalid server URL")
	}
	target, err := base.Parse(raw)
	if err != nil || target.User != nil || target.Fragment != "" {
		return nil, errors.New("invalid archive URL")
	}
	if target.Scheme == base.Scheme && target.Host == base.Host {
		return request(ctx, target.String(), token, nil, bundles.MaxCompressed)
	}
	if target.Scheme != "https" {
		return nil, errors.New("expected HTTPS archive URL")
	}
	return request(ctx, target.String(), "", nil, bundles.MaxCompressed)
}

func fetchBundle(ctx context.Context, server, raw, token, digest, dir string) error {
	if digest != "" && !ids.ValidSHA256(digest) {
		return errors.New("invalid bundle digest")
	}
	archive, err := download(ctx, server, raw, token)
	if err != nil {
		return err
	}
	if digest != "" && protocol.Digest(archive) != digest {
		return errors.New("bundle digest mismatch")
	}
	return bundles.Unpack(ctx, dir, archive)
}
