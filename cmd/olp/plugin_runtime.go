package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/dockerproxy"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func runnerImage() string { return "ghcr.io/tyk-swe/olp-runner:" + Version }

func proxyToken(path string) (string, error) {
	data, err := secrets.ReadRawFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (c PluginRuntimeConfig) driver(installation string) (runtime.Driver, error) {
	switch c.Driver {
	case "docker":
		token, err := proxyToken(c.DockerProxyTokenFile)
		if err != nil {
			return nil, err
		}
		client, err := dockerproxy.NewClient(c.DockerProxyURL, token)
		if err != nil {
			return nil, err
		}
		return runtime.NewDockerDriver(client), nil
	case "kubernetes":
		cfg, err := rest.InClusterConfig()
		if err != nil {
			return nil, err
		}
		client, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return nil, err
		}
		return runtime.NewKubernetesDriver(client, runtime.KubernetesConfig{Namespace: c.K8sNamespace, InstallationID: installation, RunnerImage: c.RunnerImage})
	default:
		return nil, nil
	}
}

func runDockerProxy(ctx context.Context, getenv func(string) string) error {
	token, err := proxyToken(getenv("OLP_PLUGIN_DOCKER_PROXY_TOKEN_FILE"))
	if err != nil {
		return err
	}
	proxy, err := dockerproxy.NewServer(dockerproxy.Config{
		EngineURL: cmp.Or(getenv("OLP_PLUGIN_DOCKER_ENGINE_URL"), "unix:///var/run/docker.sock"),
		Token:     token, InstallationID: cmp.Or(getenv("OLP_PLUGIN_DOCKER_SCOPE"), "olp"),
		RunnerImage: cmp.Or(getenv("OLP_PLUGIN_RUNNER_IMAGE"), runnerImage()),
		NetworkName: getenv("OLP_PLUGIN_DOCKER_NETWORK"),
	})
	if err != nil {
		return err
	}
	server := proxy.HTTPServer(cmp.Or(getenv("OLP_PLUGIN_DOCKER_PROXY_LISTEN_ADDR"), "0.0.0.0:2375"))
	defer context.AfterFunc(ctx, func() { _ = server.Close() })()
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
