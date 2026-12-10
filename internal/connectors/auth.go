package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/tyk-swe/olp/internal/connectors/cloud"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

var (
	ErrAuthentication     = cloud.ErrUnavailable
	ErrCredentialRejected = cloud.ErrRejected
)

type Auth struct {
	Signer Signer
	cloud  *cloud.Source
}

func NewAuth(policy *egress.Policy, getenv func(string) string) *Auth {
	return newAuth(cloud.Standard(policy, getenv))
}

func NewSigningAuth(policy *egress.Policy, getenv func(string) string, signer Signer) *Auth {
	return &Auth{Signer: signer, cloud: cloud.NewSource(cloud.Standard(policy, getenv))}
}

func newAuth(dependencies cloud.Dependencies) *Auth {
	return &Auth{cloud: cloud.NewSource(dependencies)}
}

func (a *Auth) Apply(ctx context.Context, req *http.Request, c Config, secret, body []byte) (egress.Sensitive, error) {
	if c.Kind == KindVertexAI && !vertexDestination(c, req.URL) {
		return egress.Sensitive{}, ErrAuthentication
	}
	if c.CredentialSource == "caller" {
		if err := ValidateCredentialSource(c.CredentialSource, c.Kind, c.AuthMode); err != nil {
			return egress.Sensitive{}, ErrCredentialRejected
		}
	}
	authenticator, ok := authenticators[c.AuthMode]
	if !ok {
		return egress.Sensitive{}, ErrCredentialRejected
	}
	placed, err := c.host(req, secret)
	if err != nil {
		return egress.Sensitive{}, err
	}
	authorized, err := authenticator.authenticate(a, ctx, req, c, secret)
	if err != nil {
		return egress.Sensitive{}, err
	}
	sensitive := append(append([]string{string(secret)}, placed...), authorized.sensitive...)
	if authorized.sign != nil {
		signed, err := authorized.sign(ctx, req, body)
		if err != nil {
			return egress.Sensitive{}, err
		}
		sensitive = append(sensitive, signed...)
	}
	if c.Plugin != nil {
		signed, err := c.Plugin.sign(ctx, a.Signer, c.PluginOptions, req, secret, body, sensitive)
		if err != nil {
			return egress.Sensitive{}, err
		}
		sensitive = append(sensitive, signed...)
	}
	var applied egress.Sensitive
	applied.Add(sensitive...)
	return applied, nil
}

type authenticator struct {
	credential   bool
	authenticate func(a *Auth, ctx context.Context, req *http.Request, c Config, secret []byte) (authorization, error)
}

type authorization struct {
	sensitive []string
	sign      func(ctx context.Context, req *http.Request, body []byte) ([]string, error)
}

type AuthMode string

const (
	AuthNone              AuthMode = "none"
	AuthAPIKey            AuthMode = "api_key"
	AuthHeaders           AuthMode = "headers"
	AuthADC               AuthMode = "adc"
	AuthServiceAccount    AuthMode = "service_account"
	AuthAzureDefault      AuthMode = "azure_default"
	AuthAzureClientSecret AuthMode = "azure_client_secret"
	AuthDefaultChain      AuthMode = "default_chain"
	AuthStatic            AuthMode = "static"
	AuthIBMIAM            AuthMode = "ibm_iam"
	AuthStaticCredential  AuthMode = "static_credential"
	AuthGrant             AuthMode = "grant"
)

var authenticators = map[AuthMode]authenticator{
	AuthNone:              {authenticate: (*Auth).authenticateNone},
	AuthAPIKey:            {credential: true, authenticate: (*Auth).authenticateAPIKey},
	AuthHeaders:           {credential: true, authenticate: (*Auth).authenticateHeaders},
	AuthADC:               {authenticate: (*Auth).authenticateGoogle},
	AuthServiceAccount:    {credential: true, authenticate: (*Auth).authenticateGoogle},
	AuthAzureDefault:      {authenticate: (*Auth).authenticateAzure},
	AuthAzureClientSecret: {credential: true, authenticate: (*Auth).authenticateAzure},
	AuthDefaultChain:      {authenticate: (*Auth).authenticateAWS},
	AuthStatic:            {credential: true, authenticate: (*Auth).authenticateAWS},
	AuthIBMIAM:            {credential: true, authenticate: (*Auth).authenticateIBM},
	AuthStaticCredential:  {credential: true, authenticate: (*Auth).authenticatePlaced},
	AuthGrant:             {credential: true, authenticate: (*Auth).authenticatePlaced},
}

func SecretRequired(mode AuthMode) bool {
	authenticator, ok := authenticators[mode]
	return !ok || authenticator.credential
}

func (*Auth) authenticateNone(context.Context, *http.Request, Config, []byte) (authorization, error) {
	return authorization{}, nil
}

func (*Auth) authenticatePlaced(context.Context, *http.Request, Config, []byte) (authorization, error) {
	return authorization{}, nil
}

func (*Auth) authenticateAPIKey(_ context.Context, req *http.Request, c Config, secret []byte) (authorization, error) {
	if len(secret) == 0 || strings.ContainsAny(string(secret), "\r\n\x00") {
		return authorization{}, ErrCredentialRejected
	}
	switch c.Kind {
	case KindAnthropic:
		req.Header.Set("X-Api-Key", string(secret))
	case KindGemini:
		req.Header.Set("X-Goog-Api-Key", string(secret))
	case KindAzureOpenAI, KindAzureAISearch:
		req.Header.Set("Api-Key", string(secret))
	default:
		if placement, ok := vendors.CredentialFor(c.VendorID); ok {
			req.Header.Set(placement.Header, placement.Scheme+string(secret))
			break
		}
		req.Header.Set("Authorization", "Bearer "+string(secret))
	}
	return authorization{}, nil
}

func (*Auth) authenticateHeaders(_ context.Context, req *http.Request, c Config, secret []byte) (authorization, error) {
	if err := egress.ApplyCredentialHeaders(req.Header, c.CredentialHeaders, secret); err != nil {
		return authorization{}, ErrCredentialRejected
	}
	var sensitive []string
	for _, h := range c.CredentialHeaders {
		sensitive = append(sensitive, req.Header.Get(h))
	}
	return authorization{sensitive: sensitive}, nil
}

func (a *Auth) authenticateGoogle(ctx context.Context, req *http.Request, c Config, secret []byte) (authorization, error) {
	token, err := a.googleToken(ctx, c, secret)
	if err != nil {
		return authorization{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return authorization{sensitive: []string{token}}, nil
}

func (a *Auth) authenticateAzure(ctx context.Context, req *http.Request, c Config, secret []byte) (authorization, error) {
	token, err := a.azureToken(ctx, c, secret, c.azureScope())
	if err != nil {
		return authorization{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return authorization{sensitive: []string{token}}, nil
}

func (a *Auth) authenticateIBM(ctx context.Context, req *http.Request, c Config, secret []byte) (authorization, error) {
	token, err := a.cloud.IBMToken(ctx, cacheKey(c, secret), secret)
	if err != nil {
		return authorization{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return authorization{sensitive: []string{token}}, nil
}

func (a *Auth) authenticateAWS(ctx context.Context, req *http.Request, c Config, secret []byte) (authorization, error) {
	creds, err := a.awsCredentials(ctx, c, secret)
	if err != nil {
		return authorization{}, err
	}
	if c.traits().awsBearer {
		token, err := sagemakerToken(ctx, creds, c.CloudRegion, time.Now())
		if err != nil {
			return authorization{}, ErrAuthentication
		}
		req.Header.Set("Authorization", "Bearer "+token)
		return authorization{sensitive: []string{creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken, token}}, nil
	}
	sign := func(ctx context.Context, req *http.Request, body []byte) ([]string, error) {
		hash := sha256.Sum256(body)
		signer := v4.NewSigner(func(options *v4.SignerOptions) {
			options.DisableURIPathEscaping = c.awsService() == "s3"
		})
		if err := signer.SignHTTP(ctx, creds, req, hex.EncodeToString(hash[:]), c.awsService(), c.CloudRegion, time.Now()); err != nil {
			return nil, ErrAuthentication
		}
		header := req.Header.Get("Authorization")
		return []string{header, sigV4Signature(header)}, nil
	}
	return authorization{sensitive: []string{creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken}, sign: sign}, nil
}

const azureStorageScope = "https://storage.azure.com/.default"

func (a *Auth) ApplyAzureStorage(ctx context.Context, req *http.Request, mode AuthMode, secret []byte) (egress.Sensitive, error) {
	if !storageDestination(req.URL, "azure_blob") {
		return egress.Sensitive{}, ErrAuthentication
	}
	if mode != AuthAzureDefault && mode != AuthAzureClientSecret {
		return egress.Sensitive{}, ErrCredentialRejected
	}
	token, err := a.azureToken(ctx, Config{Kind: "azure_blob", AuthMode: mode}, secret, azureStorageScope)
	if err != nil {
		return egress.Sensitive{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var sensitive egress.Sensitive
	sensitive.Add(string(secret), token)
	return sensitive, nil
}

func (a *Auth) ApplyAWSStorage(ctx context.Context, req *http.Request, region string, mode AuthMode, secret, body []byte) (egress.Sensitive, error) {
	if mode != AuthStatic && mode != AuthDefaultChain {
		return egress.Sensitive{}, ErrCredentialRejected
	}
	cfg := Config{Kind: "s3", SigningService: "s3", CloudRegion: region, AuthMode: mode}
	authorized, err := a.authenticateAWS(ctx, req, cfg, secret)
	if err != nil {
		return egress.Sensitive{}, err
	}
	signed, err := authorized.sign(ctx, req, body)
	if err != nil {
		return egress.Sensitive{}, err
	}
	var sensitive egress.Sensitive
	sensitive.Add(append(append([]string{string(secret)}, authorized.sensitive...), signed...)...)
	return sensitive, nil
}

func sigV4Signature(authorization string) string {
	_, parameter, found := strings.Cut(authorization, "Signature=")
	if !found {
		return ""
	}
	signature, _, _ := strings.Cut(parameter, ",")
	return signature
}

func cacheKey(c Config, secret []byte) cloud.Key {
	return sha256.Sum256(append([]byte(string(c.Kind)+"\x00"+string(c.AuthMode)+"\x00"+c.CloudRegion+"\x00"+c.CloudProject+"\x00"+c.ProfileID+"\x00"+c.ProfileRevision+"\x00"+c.azureScope()+"\x00"), secret...))
}

func identityOf(c Config, storedMode AuthMode, secret []byte) cloud.Credential {
	if c.AuthMode == storedMode {
		return cloud.Stored(secret)
	}
	return cloud.Ambient()
}

func (a *Auth) googleToken(ctx context.Context, c Config, secret []byte) (string, error) {
	return a.cloud.GoogleToken(ctx, cacheKey(c, secret), identityOf(c, AuthServiceAccount, secret))
}

func (a *Auth) azureToken(ctx context.Context, c Config, secret []byte, scope string) (string, error) {
	return a.cloud.AzureToken(ctx, cacheKey(c, secret), identityOf(c, AuthAzureClientSecret, secret), scope)
}

func (a *Auth) awsCredentials(ctx context.Context, c Config, secret []byte) (aws.Credentials, error) {
	return a.cloud.AWSCredentials(ctx, cacheKey(c, secret), identityOf(c, AuthStatic, secret), c.CloudRegion)
}

func (a *Auth) AWSWorkloadCredentials(ctx context.Context, region string) (aws.Credentials, error) {
	return a.cloud.AWSWorkloadCredentials(ctx, cacheKey(Config{AuthMode: AuthDefaultChain, CloudRegion: region}, nil), region)
}

func ValidateCredentialSource(source string, kind Kind, mode AuthMode) error {
	switch source {
	case "", "operator":
		return nil
	case "caller":
		if kind != KindPlugin && (mode == AuthAPIKey || mode == AuthHeaders || mode == AuthStatic) {
			return nil
		}
		return errors.New("Caller credentials require API-key, declared-header, or static AWS authentication on a built-in connector.")
	default:
		return errors.New("Choose operator or caller credentials.")
	}
}

func NewBillingAuth(policy *egress.Policy, client *http.Client, getenv func(string) string) *Auth {
	return newAuth(cloud.Billing(policy, client.Transport, getenv))
}

func (a *Auth) ApplyGoogleBigQuery(ctx context.Context, req *http.Request, mode AuthMode, secret []byte) (egress.Sensitive, error) {
	if req.URL == nil || req.URL.Scheme != "https" || req.URL.Hostname() != "bigquery.googleapis.com" ||
		req.URL.User != nil || req.URL.Opaque != "" || (req.URL.Port() != "" && req.URL.Port() != "443") {
		return egress.Sensitive{}, ErrAuthentication
	}
	if mode != AuthADC && mode != AuthServiceAccount {
		return egress.Sensitive{}, ErrCredentialRejected
	}
	token, err := a.googleToken(ctx, Config{Kind: KindVertexAI, AuthMode: mode}, secret)
	if err != nil {
		return egress.Sensitive{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var sensitive egress.Sensitive
	sensitive.Add(string(secret), token)
	return sensitive, nil
}
