package dockerproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type CreateRequest struct {
	Env map[string]string `json:"env"`
}

type Container struct {
	ID       string `json:"id"`
	State    string `json:"state,omitempty"`
	ExitCode int    `json:"exitCode,omitempty"`
}

type Logs struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
}

type Client struct{ api endpoint }

type endpoint struct {
	base, token string
	http        *http.Client
}

type HTTPError int

func (e HTTPError) Error() string { return fmt.Sprintf("container API returned HTTP %d", e) }

var containerID = regexp.MustCompile("^[a-f0-9]{64}$")

const containers = "/v1/containers"

func NewClient(baseURL, token string) (*Client, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("missing proxy token")
	}
	api, err := newEndpoint(baseURL, token, 70*time.Second)
	if err != nil {
		return nil, err
	}
	return &Client{api}, nil
}

func newEndpoint(address, token string, timeout time.Duration) (endpoint, error) {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return endpoint{}, errors.New("invalid endpoint")
	}
	transport := &http.Transport{MaxResponseHeaderBytes: 32 << 10, IdleConnTimeout: time.Minute}
	base := strings.TrimRight(address, "/")
	switch u.Scheme {
	case "unix":
		if u.Host != "" || !strings.HasPrefix(u.Path, "/") {
			return endpoint{}, errors.New("expected absolute socket path")
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
		}
		base = "http://localhost"
	case "http", "https":
		if u.Host == "" {
			return endpoint{}, errors.New("missing endpoint host")
		}
	default:
		return endpoint{}, errors.New("unsupported endpoint scheme")
	}
	return endpoint{base, token, &http.Client{
		Transport: transport, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (e endpoint) request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, e.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if e.token != "" {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, HTTPError(resp.StatusCode)
	}
	return resp, nil
}

func (e endpoint) call(ctx context.Context, method, path string, body []byte, out any) error {
	resp, err := e.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		return nil
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("oversized container response")
	}
	return json.Unmarshal(data, out)
}

func (c *Client) Health(ctx context.Context) error {
	return c.api.call(ctx, "GET", "/healthz", nil, nil)
}

func (c *Client) Stage(ctx context.Context, in CreateRequest) (Container, error) {
	return c.create(ctx, "stage", in)
}

func (c *Client) Runner(ctx context.Context, in CreateRequest) (Container, error) {
	return c.create(ctx, "runner", in)
}

func (c *Client) create(ctx context.Context, role string, in CreateRequest) (Container, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return Container{}, err
	}
	var result Container
	err = c.api.call(ctx, "POST", containers+"/"+role, body, &result)
	return result, err
}

func (c *Client) List(ctx context.Context) ([]Container, error) {
	var result []Container
	err := c.api.call(ctx, "GET", containers, nil, &result)
	return result, err
}

func (c *Client) Inspect(ctx context.Context, id string) (Container, error) {
	var result Container
	err := c.container(ctx, "GET", id, "", &result)
	return result, err
}

func (c *Client) Delete(ctx context.Context, id string) error {
	return c.container(ctx, "DELETE", id, "", nil)
}

func (c *Client) Logs(ctx context.Context, id string, tail int) (Logs, error) {
	var result Logs
	err := c.container(ctx, "GET", id, "/logs?tail="+strconv.Itoa(tail), &result)
	return result, err
}

func (c *Client) container(ctx context.Context, method, id, suffix string, out any) error {
	if !containerID.MatchString(id) {
		return HTTPError(http.StatusBadRequest)
	}
	return c.api.call(ctx, method, containers+"/"+id+suffix, nil, out)
}
