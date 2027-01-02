package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/agent"
	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/link"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

type containerRunner struct {
	work, state string
	pins        []asset
}

type completion struct {
	Manifest         *protocol.Manifest         `json:"manifest,omitempty"`
	SuggestedOrigins []protocol.SuggestedOrigin `json:"suggested_origins"`
	Bundle           []byte                     `json:"bundle,omitempty"`
	ErrorDetail      string                     `json:"error_detail,omitempty"`
	Logs             string                     `json:"logs"`
}

func (c containerRunner) stage(ctx context.Context) error {
	server := strings.TrimRight(os.Getenv("OLP_STAGE_URL"), "/")
	job, token := os.Getenv("OLP_STAGE_JOB_ID"), os.Getenv("OLP_STAGE_TOKEN")
	if _, err := link.InternalEndpoint(server); err != nil || token == "" || job == "" || job == "." || job == ".." || strings.ContainsAny(job, "/%?#") {
		return errors.New("invalid stage callback configuration")
	}
	result := c.build(ctx, server, token)
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = request(ctx, server+runnerAPI+"stage-jobs/"+job+"/complete", token, body, 1<<20)
	if err != nil {
		return err
	}
	if result.ErrorDetail != "" {
		return errors.New(result.ErrorDetail)
	}
	return nil
}

func failedStage(detail string) completion {
	return completion{ErrorDetail: detail, Logs: "Staging failed. " + detail, SuggestedOrigins: []protocol.SuggestedOrigin{}}
}

func (c containerRunner) source(ctx context.Context, server, token string) (string, error) {
	upload := os.Getenv("OLP_STAGE_UPLOAD_URL")
	if upload == "" {
		input := protocol.StageInput{Source: os.Getenv("OLP_STAGE_SOURCE")}
		return input.Source, input.Validate()
	}
	data, err := download(ctx, server, upload, token)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(c.work, "upload")
	if err := bundles.Unpack(ctx, dir, data); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(entries) == 1 && entries[0].Type().IsRegular() && entries[0].Name() != "package.json" {
		return filepath.Join(dir, entries[0].Name()), nil
	}
	return dir, nil
}

func (c containerRunner) build(ctx context.Context, server, token string) completion {
	pi, err := strconv.ParseBool(cmp.Or(os.Getenv("OLP_STAGE_PI"), "false"))
	if err != nil {
		return failedStage("Invalid Pi setting")
	}
	source, err := c.source(ctx, server, token)
	if err != nil {
		return failedStage("Cannot prepare package source")
	}
	bun, err := bunPath(ctx)
	if err != nil {
		return failedStage("Cannot verify Bun version")
	}
	dir := filepath.Join(c.work, "stage")
	b, err := stagePackage(ctx, dir, source, pi)
	if err != nil {
		return failedStage("Cannot stage package or dependencies, " + bundle.StageReason(err))
	}
	p := protocol.Permissions{Origins: []string{}, Files: []string{}, Executables: []string{}}
	m, endpoints, err := finishStage(ctx, dir, bun, b, []byte("{}"), p, c)
	if err != nil {
		return failedStage("Cannot verify runtime or inspect provider offline")
	}
	hints, err := bundles.DetectOriginHints(ctx, filepath.Join(dir, "plugin"), endpoints)
	if err != nil {
		return failedStage("Cannot inspect package origins")
	}
	data, _, err := bundles.Pack(ctx, dir)
	if err != nil {
		return failedStage("Cannot pack snapshot")
	}
	return completion{Manifest: &m, SuggestedOrigins: hints, Bundle: data, Logs: "Staged package, verified runtime, inspected providers offline and packed snapshot"}
}

func (c containerRunner) serve(ctx context.Context) error {
	server := strings.TrimRight(os.Getenv("OLP_SERVER_URL"), "/")
	target, err := link.InternalEndpoint(server)
	if err != nil {
		return err
	}
	token, digest := os.Getenv("OLP_RUNNER_TOKEN"), os.Getenv("OLP_BUNDLE_DIGEST")
	provider, build := os.Getenv("OLP_PROVIDER"), os.Getenv("OLP_BUILD_DIGEST")
	options, err := optionsObject([]byte(cmp.Or(os.Getenv("OLP_OPTIONS_JSON"), "{}")))
	if err != nil || token == "" || provider == "" || !ids.ValidSHA256(build) || !ids.ValidSHA256(digest) {
		return errors.New("invalid container runner settings")
	}
	dir := filepath.Join(c.work, "bundle")
	if err := fetchBundle(ctx, server, server+runnerAPI+"bundles/"+digest, token, digest, dir); err != nil {
		return err
	}
	m, paths, err := verifySnapshot(ctx, dir, c.pins)
	if err != nil {
		return err
	}
	pairing := protocol.Pairing{BuildDigest: build, Provider: provider, Placement: protocol.Managed,
		Fingerprint: protocol.Digest([]byte(token)), SettingsDigest: protocol.Digest(options)}
	if build != m.Digest() || !pairing.Matches(m) {
		return errors.New("provider or build digest mismatch")
	}
	paths.State = c.state
	proxy := &agent.Container{RunnerID: os.Getenv("OLP_RUNNER_ID"), HTTPProxy: os.Getenv("HTTP_PROXY"), HTTPSProxy: os.Getenv("HTTPS_PROXY"), NoProxy: os.Getenv("NO_PROXY")}
	a, err := agent.New(ctx, agent.Config{Pairing: pairing, Spec: m.Name, Options: options, Sandbox: paths, Container: proxy})
	if err != nil {
		return err
	}
	return errors.Join(link.ServeInternal(a.Context(), target, token, a), a.Close())
}
