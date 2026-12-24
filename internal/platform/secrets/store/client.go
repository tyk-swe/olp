package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	cloudauth "cloud.google.com/go/auth"
	googlecredentials "cloud.google.com/go/auth/credentials"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"golang.org/x/sync/singleflight"
)

const timeout = 15 * time.Second
const maxSecret = 64 << 10
const maxAWSConfigs = 16

type credentialResult struct {
	credential *cloudauth.Credentials
	err        error
}

// Resolver uses ambient cloud workload identity. A Vault deployment supplies a
// trusted origin, mounted JWT, role and auth mount; no access token belongs in
// a reference.
type Resolver struct {
	client      *http.Client
	vaultClient *http.Client
	policy      egress.Policy
	mu          sync.Mutex
	google      chan credentialResult
	azure       azcore.TokenCredential
	aws         map[string]aws.Config
	awsOrder    []string
	awsLoads    singleflight.Group
	loadAWS     func(context.Context, string) (aws.Config, error)
	getenv      func(string) string
}

func New(p egress.Policy, getenv func(string) string) *Resolver {
	client := &http.Client{Transport: boundedTransport{http.DefaultTransport}, Timeout: timeout}
	vault := p.Client(timeout)
	vault.Timeout = timeout
	vault.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Resolver{
		client:      client,
		vaultClient: vault,
		policy:      p,
		getenv:      getenv,
		aws:         map[string]aws.Config{},
		loadAWS: func(ctx context.Context, region string) (aws.Config, error) {
			return config.LoadDefaultConfig(ctx, config.WithRegion(region), config.WithHTTPClient(client), config.WithRetryMaxAttempts(1))
		},
	}
}

// Limit SDK responses as well as the REST adapters. Cloud SDK unmarshalling
// happens after this transport and must not allocate an unbounded body.
type boundedTransport struct{ http.RoundTripper }

func (transport boundedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.RoundTripper.RoundTrip(request)
	if err == nil && response.Body != nil {
		response.Body = http.MaxBytesReader(nil, response.Body, 256<<10)
	}
	return response, err
}

func (r *Resolver) awsConfig(ctx context.Context, region string) (aws.Config, error) {
	r.mu.Lock()
	if value, ok := r.aws[region]; ok {
		r.touchAWSRegionLocked(region)
		r.mu.Unlock()
		return value, nil
	}
	r.mu.Unlock()

	if ctx.Err() != nil {
		return aws.Config{}, fmt.Errorf("%w: AWS configuration failed", ErrUnavailable)
	}

	ch := r.awsLoads.DoChan(region, func() (any, error) {
		r.mu.Lock()
		if value, ok := r.aws[region]; ok {
			r.touchAWSRegionLocked(region)
			r.mu.Unlock()
			return value, nil
		}
		load := r.loadAWS
		client := r.client
		r.mu.Unlock()

		loadCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		var (
			value aws.Config
			err   error
		)
		if load != nil {
			value, err = load(loadCtx, region)
		} else {
			value, err = config.LoadDefaultConfig(loadCtx, config.WithRegion(region), config.WithHTTPClient(client), config.WithRetryMaxAttempts(1))
		}
		if err != nil {
			return aws.Config{}, err
		}

		r.mu.Lock()
		r.putAWSConfigLocked(region, value)
		r.mu.Unlock()
		return value, nil
	})

	select {
	case result := <-ch:
		if result.Err != nil {
			return aws.Config{}, fmt.Errorf("%w: AWS configuration failed", ErrUnavailable)
		}
		value, ok := result.Val.(aws.Config)
		if !ok {
			return aws.Config{}, fmt.Errorf("%w: AWS configuration failed", ErrUnavailable)
		}
		return value, nil
	case <-ctx.Done():
		return aws.Config{}, fmt.Errorf("%w: AWS configuration failed", ErrUnavailable)
	}
}

func (r *Resolver) touchAWSRegionLocked(region string) {
	idx := slices.Index(r.awsOrder, region)
	if idx < 0 || idx == len(r.awsOrder)-1 {
		return
	}
	copy(r.awsOrder[idx:], r.awsOrder[idx+1:])
	r.awsOrder[len(r.awsOrder)-1] = region
}

func (r *Resolver) putAWSConfigLocked(region string, value aws.Config) {
	if r.aws == nil {
		r.aws = make(map[string]aws.Config)
	}
	if _, exists := r.aws[region]; exists {
		r.aws[region] = value
		r.touchAWSRegionLocked(region)
		return
	}
	if len(r.aws) >= maxAWSConfigs && len(r.awsOrder) > 0 {
		delete(r.aws, r.awsOrder[0])
		copy(r.awsOrder, r.awsOrder[1:])
		r.awsOrder[len(r.awsOrder)-1] = region
	} else {
		r.awsOrder = append(r.awsOrder, region)
	}
	r.aws[region] = value
}

func (r *Resolver) googleToken(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.google == nil {
		r.google = make(chan credentialResult, 1)
		result := r.google
		options := &googlecredentials.DetectOptions{Scopes: []string{"https://www.googleapis.com/auth/cloud-platform"}, Client: r.client, DisableAsyncRefresh: true, Logger: slog.New(slog.DiscardHandler)}
		go func() {
			credential, err := googlecredentials.DetectDefault(options)
			result <- credentialResult{credential, err}
		}()
	}
	result := r.google
	r.mu.Unlock()
	select {
	case value := <-result:
		result <- value
		if value.err != nil || value.credential == nil {
			return "", fmt.Errorf("%w: Google credential discovery failed", ErrUnavailable)
		}
		token, err := value.credential.Token(ctx)
		if err != nil || token.Value == "" {
			return "", fmt.Errorf("%w: Google token request failed", ErrUnavailable)
		}
		return token.Value, nil
	case <-ctx.Done():
		return "", fmt.Errorf("%w: Google credential discovery: %w", ErrUnavailable, ctx.Err())
	}
}

func (r *Resolver) azureToken(ctx context.Context, host string) (string, error) {
	r.mu.Lock()
	credential := r.azure
	if credential == nil {
		options := azcore.ClientOptions{Transport: r.client}
		var err error
		if r.getenv("AZURE_FEDERATED_TOKEN_FILE") != "" {
			credential, err = azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{ClientOptions: options})
		} else {
			managed := &azidentity.ManagedIdentityCredentialOptions{ClientOptions: options}
			if id := r.getenv("AZURE_CLIENT_ID"); id != "" {
				managed.ID = azidentity.ClientID(id)
			}
			credential, err = azidentity.NewManagedIdentityCredential(managed)
		}
		if err != nil {
			r.mu.Unlock()
			return "", fmt.Errorf("%w: Azure credential initialization failed", ErrUnavailable)
		}
		r.azure = credential
	}
	r.mu.Unlock()
	scope, ok := azureVaultScope(host)
	if !ok {
		return "", ErrUnavailable
	}
	token, err := credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope}})
	if err != nil || token.Token == "" {
		return "", fmt.Errorf("%w: Azure vault token request failed", ErrUnavailable)
	}
	return token.Token, nil
}

var azureVaultName = regexp.MustCompile(`^[a-z][a-z0-9-]{1,22}[a-z0-9]$`)

func azureVaultScope(host string) (string, bool) {
	lower := strings.ToLower(host)
	for _, cloud := range [...]struct{ suffix, scope string }{
		{".vault.azure.net", "https://vault.azure.net/.default"},
		{".vault.usgovcloudapi.net", "https://vault.usgovcloudapi.net/.default"},
		{".vault.azure.cn", "https://vault.azure.cn/.default"},
	} {
		if name, ok := strings.CutSuffix(lower, cloud.suffix); ok && azureVaultName.MatchString(name) {
			return cloud.scope, true
		}
	}
	return "", false
}

func azureResource(raw, kind string, versioned bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return nil, ErrUnavailable
	}
	if _, ok := azureVaultScope(u.Hostname()); !ok {
		return nil, ErrUnavailable
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	want := 2
	if versioned {
		want = 3
	}
	if len(parts) != want || parts[0] != kind {
		return nil, ErrUnavailable
	}
	for _, part := range parts[1:] {
		if !component.MatchString(part) {
			return nil, ErrUnavailable
		}
	}
	if versioned && len(parts[2]) != 32 {
		return nil, ErrUnavailable
	}
	return u, nil
}

var vaultPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func vaultResource(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !strings.HasPrefix(u.Path, "/v1/") {
		return nil, ErrUnavailable
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(u.Path, "/v1/"), "/") {
		if part == "." || part == ".." || !vaultPart.MatchString(part) {
			return nil, ErrUnavailable
		}
	}
	return u, nil
}

func requestJSON[T any](ctx context.Context, client *http.Client, method, endpoint string, headers map[string]string, body map[string]string, out *T) error {
	var encoded []byte
	var err error
	if body != nil {
		encoded, err = json.Marshal(body)
		defer clear(encoded)
		if err != nil {
			return ErrUnavailable
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return ErrUnavailable
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		if network, ok := errors.AsType[*net.OpError](err); ok {
			return fmt.Errorf("%w: %s %s: %w", ErrUnavailable, method, request.URL.Host, network)
		}
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", ErrUnavailable, ctx.Err())
		}
		return fmt.Errorf("%w: %s request to %s failed", ErrUnavailable, method, request.URL.Host)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %s %s returned HTTP %d", ErrUnavailable, method, request.URL.Host, response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 256<<10+1))
	defer clear(data)
	if err != nil || len(data) > 256<<10 {
		return fmt.Errorf("%w: cannot read bounded response from %s", ErrUnavailable, request.URL.Host)
	}
	if json.Unmarshal(data, out) != nil {
		return fmt.Errorf("%w: invalid JSON response from %s", ErrUnavailable, request.URL.Host)
	}
	return nil
}
