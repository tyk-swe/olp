package runtime

import (
	"context"
	"errors"
	"strconv"

	"github.com/tyk-swe/olp/internal/code/runner/dockerproxy"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type ContainerRef string
type ContainerState struct {
	State    string
	ExitCode int
}

type Logs = dockerproxy.Logs
type StageSpec struct {
	JobID, Token, ServerURL, UploadURL, ProxyURL string
	Input                                        protocol.StageInput
}

type RunnerSpec struct {
	RunnerID, Token, ServerURL, BundleDigest, BuildDigest, Provider, OptionsJSON, ProxyURL string
}

func (s StageSpec) env() map[string]string {
	return map[string]string{
		"OLP_STAGE_JOB_ID": s.JobID, "OLP_STAGE_TOKEN": s.Token, "OLP_STAGE_URL": s.ServerURL,
		"OLP_STAGE_SOURCE": s.Input.Source, "OLP_STAGE_PI": strconv.FormatBool(s.Input.IncludePi), "OLP_STAGE_UPLOAD_URL": s.UploadURL,
		"HTTP_PROXY": s.ProxyURL, "HTTPS_PROXY": s.ProxyURL,
	}
}

func (s RunnerSpec) env() map[string]string {
	return map[string]string{
		"OLP_RUNNER_ID": s.RunnerID, "OLP_RUNNER_TOKEN": s.Token, "OLP_SERVER_URL": s.ServerURL,
		"OLP_BUNDLE_DIGEST": s.BundleDigest, "OLP_BUILD_DIGEST": s.BuildDigest, "OLP_PROVIDER": s.Provider,
		"OLP_OPTIONS_JSON": s.OptionsJSON, "HTTP_PROXY": s.ProxyURL, "HTTPS_PROXY": s.ProxyURL,
	}
}

type Driver interface {
	Kind() string
	Health(context.Context) error
	RunStage(context.Context, StageSpec) (ContainerRef, error)
	StartRunner(context.Context, RunnerSpec) (ContainerRef, error)
	Stop(context.Context, ContainerRef) error
	Inspect(context.Context, ContainerRef) (ContainerState, error)
	Logs(context.Context, ContainerRef, int) (Logs, error)
	ListManaged(context.Context) ([]ContainerRef, error)
}

var ErrNotFound = errors.New("container not found")

type DockerDriver struct{ client *dockerproxy.Client }

func NewDockerDriver(client *dockerproxy.Client) *DockerDriver { return &DockerDriver{client} }
func (*DockerDriver) Kind() string                             { return "docker" }
func (d *DockerDriver) Health(ctx context.Context) error       { return d.client.Health(ctx) }
func (d *DockerDriver) RunStage(ctx context.Context, s StageSpec) (ContainerRef, error) {
	c, err := d.client.Stage(ctx, dockerproxy.CreateRequest{Env: s.env()})
	return ContainerRef(c.ID), err
}

func (d *DockerDriver) StartRunner(ctx context.Context, s RunnerSpec) (ContainerRef, error) {
	c, err := d.client.Runner(ctx, dockerproxy.CreateRequest{Env: s.env()})
	return ContainerRef(c.ID), err
}

func (d *DockerDriver) Stop(ctx context.Context, ref ContainerRef) error {
	err := d.client.Delete(ctx, string(ref))
	if errors.Is(err, dockerproxy.HTTPError(404)) {
		return nil
	}
	return err
}

func (d *DockerDriver) Inspect(ctx context.Context, ref ContainerRef) (ContainerState, error) {
	c, err := d.client.Inspect(ctx, string(ref))
	if errors.Is(err, dockerproxy.HTTPError(404)) {
		return ContainerState{}, ErrNotFound
	}
	return ContainerState{c.State, c.ExitCode}, err
}

func tailLines(n int) int { return min(1000, max(1, n)) }
func (d *DockerDriver) Logs(ctx context.Context, ref ContainerRef, tail int) (Logs, error) {
	return d.client.Logs(ctx, string(ref), tailLines(tail))
}

func (d *DockerDriver) ListManaged(ctx context.Context) ([]ContainerRef, error) {
	rows, err := d.client.List(ctx)
	if err != nil {
		return nil, err
	}
	refs := make([]ContainerRef, len(rows))
	for i, c := range rows {
		refs[i] = ContainerRef(c.ID)
	}
	return refs, nil
}
