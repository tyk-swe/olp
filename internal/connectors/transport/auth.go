package transport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/cloud"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type Auth struct {
	signer Signer
	cloud  *cloud.Source
}

func NewAuth(policy *egress.Policy, getenv func(string) string) *Auth {
	return newAuth(cloud.Standard(policy, getenv))
}

func NewSigningAuth(policy *egress.Policy, getenv func(string) string, signer Signer) *Auth {
	return &Auth{signer: signer, cloud: cloud.NewSource(cloud.Standard(policy, getenv))}
}

func newAuth(dependencies cloud.Dependencies) *Auth {
	return &Auth{cloud: cloud.NewSource(dependencies)}
}

func (a *Auth) Apply(ctx context.Context, req *http.Request, c connectors.Config, secret, body []byte) (egress.Sensitive, error) {
	if c.Kind == connectors.KindVertexAI && !c.VertexDestination(req.URL) {
		return egress.Sensitive{}, connectors.ErrAuthentication
	}
	if c.CredentialSource == "caller" {
		if err := connectors.ValidateCredentialSource(c.CredentialSource, c.Kind, c.AuthMode); err != nil {
			return egress.Sensitive{}, connectors.ErrCredentialRejected
		}
	}
	authenticate, ok := authenticators[c.AuthMode]
	if !ok {
		return egress.Sensitive{}, connectors.ErrCredentialRejected
	}
	placed, err := host(c, req, secret)
	if err != nil {
		return egress.Sensitive{}, err
	}
	authorized, err := authenticate(a, ctx, req, c, secret)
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
		signed, err := signPlugin(c.Plugin, ctx, a.signer, c.PluginOptions, req, secret, body, sensitive)
		if err != nil {
			return egress.Sensitive{}, err
		}
		sensitive = append(sensitive, signed...)
	}
	var applied egress.Sensitive
	applied.Add(sensitive...)
	return applied, nil
}

type authenticator func(a *Auth, ctx context.Context, req *http.Request, c connectors.Config, secret []byte) (authorization, error)

type authorization struct {
	sensitive []string
	sign      func(ctx context.Context, req *http.Request, body []byte) ([]string, error)
}

var authenticators = map[connectors.AuthMode]authenticator{
	connectors.AuthNone:              (*Auth).authenticateNone,
	connectors.AuthAPIKey:            (*Auth).authenticateAPIKey,
	connectors.AuthHeaders:           (*Auth).authenticateHeaders,
	connectors.AuthADC:               (*Auth).authenticateGoogle,
	connectors.AuthServiceAccount:    (*Auth).authenticateGoogle,
	connectors.AuthAzureDefault:      (*Auth).authenticateAzure,
	connectors.AuthAzureClientSecret: (*Auth).authenticateAzure,
	connectors.AuthDefaultChain:      (*Auth).authenticateAWS,
	connectors.AuthStatic:            (*Auth).authenticateAWS,
	connectors.AuthIBMIAM:            (*Auth).authenticateIBM,
	connectors.AuthStaticCredential:  (*Auth).authenticatePlaced,
	connectors.AuthGrant:             (*Auth).authenticatePlaced,
}

func (*Auth) authenticateNone(context.Context, *http.Request, connectors.Config, []byte) (authorization, error) {
	return authorization{}, nil
}

func (*Auth) authenticatePlaced(context.Context, *http.Request, connectors.Config, []byte) (authorization, error) {
	return authorization{}, nil
}

func (*Auth) authenticateAPIKey(_ context.Context, req *http.Request, c connectors.Config, secret []byte) (authorization, error) {
	if len(secret) == 0 || strings.ContainsAny(string(secret), "\r\n\x00") {
		return authorization{}, connectors.ErrCredentialRejected
	}
	switch c.Kind {
	case connectors.KindAnthropic:
		req.Header.Set("X-Api-Key", string(secret))
	case connectors.KindGemini:
		req.Header.Set("X-Goog-Api-Key", string(secret))
	case connectors.KindAzureOpenAI, connectors.KindAzureAISearch:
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

func (*Auth) authenticateHeaders(_ context.Context, req *http.Request, c connectors.Config, secret []byte) (authorization, error) {
	if err := egress.ApplyCredentialHeaders(req.Header, c.CredentialHeaders, secret); err != nil {
		return authorization{}, connectors.ErrCredentialRejected
	}
	var sensitive []string
	for _, h := range c.CredentialHeaders {
		sensitive = append(sensitive, req.Header.Get(h))
	}
	return authorization{sensitive: sensitive}, nil
}

func (a *Auth) authenticateGoogle(ctx context.Context, req *http.Request, c connectors.Config, secret []byte) (authorization, error) {
	token, err := a.googleToken(ctx, c, secret)
	if err != nil {
		return authorization{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return authorization{sensitive: []string{token}}, nil
}

func (a *Auth) authenticateAzure(ctx context.Context, req *http.Request, c connectors.Config, secret []byte) (authorization, error) {
	token, err := a.azureToken(ctx, c, secret, c.AzureScope())
	if err != nil {
		return authorization{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return authorization{sensitive: []string{token}}, nil
}

func (a *Auth) authenticateIBM(ctx context.Context, req *http.Request, c connectors.Config, secret []byte) (authorization, error) {
	token, err := a.cloud.IBMToken(ctx, cacheKey(c, secret), secret)
	if err != nil {
		return authorization{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return authorization{sensitive: []string{token}}, nil
}

func (a *Auth) authenticateAWS(ctx context.Context, req *http.Request, c connectors.Config, secret []byte) (authorization, error) {
	creds, err := a.awsCredentials(ctx, c, secret)
	if err != nil {
		return authorization{}, err
	}
	if c.UsesAWSBearer() {
		token, err := sagemakerToken(ctx, creds, c.CloudRegion, time.Now())
		if err != nil {
			return authorization{}, connectors.ErrAuthentication
		}
		req.Header.Set("Authorization", "Bearer "+token)
		return authorization{sensitive: []string{creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken, token}}, nil
	}
	sign := func(ctx context.Context, req *http.Request, body []byte) ([]string, error) {
		hash := sha256.Sum256(body)
		payloadHash := hex.EncodeToString(hash[:])
		service := c.AWSService()
		if service == "s3" {
			req.Header.Set("X-Amz-Content-Sha256", payloadHash)
		}
		signer := v4.NewSigner(func(options *v4.SignerOptions) {
			options.DisableURIPathEscaping = service == "s3"
		})
		if err := signer.SignHTTP(ctx, creds, req, payloadHash, service, c.CloudRegion, time.Now()); err != nil {
			return nil, connectors.ErrAuthentication
		}
		header := req.Header.Get("Authorization")
		return []string{header, sigV4Signature(header)}, nil
	}
	return authorization{sensitive: []string{creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken}, sign: sign}, nil
}

const azureStorageScope = "https://storage.azure.com/.default"

func (a *Auth) ApplyAzureStorage(ctx context.Context, req *http.Request, mode connectors.AuthMode, secret []byte) (egress.Sensitive, error) {
	if !storageDestination(req.URL, "azure_blob") {
		return egress.Sensitive{}, connectors.ErrAuthentication
	}
	if mode != connectors.AuthAzureDefault && mode != connectors.AuthAzureClientSecret {
		return egress.Sensitive{}, connectors.ErrCredentialRejected
	}
	token, err := a.azureToken(ctx, connectors.Config{Kind: "azure_blob", AuthMode: mode}, secret, azureStorageScope)
	if err != nil {
		return egress.Sensitive{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var sensitive egress.Sensitive
	sensitive.Add(string(secret), token)
	return sensitive, nil
}

func (a *Auth) ApplyAWSStorage(ctx context.Context, req *http.Request, region string, mode connectors.AuthMode, secret, body []byte) (egress.Sensitive, error) {
	if mode != connectors.AuthStatic && mode != connectors.AuthDefaultChain {
		return egress.Sensitive{}, connectors.ErrCredentialRejected
	}
	cfg := connectors.Config{Kind: "s3", SigningService: "s3", CloudRegion: region, AuthMode: mode}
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

func cacheKey(c connectors.Config, secret []byte) cloud.Key {
	return sha256.Sum256(append([]byte(string(c.Kind)+"\x00"+string(c.AuthMode)+"\x00"+c.CloudRegion+"\x00"+c.CloudProject+"\x00"+c.ProfileID+"\x00"+c.ProfileRevision+"\x00"+c.AzureScope()+"\x00"), secret...))
}

func identityOf(c connectors.Config, storedMode connectors.AuthMode, secret []byte) cloud.Credential {
	if c.AuthMode == storedMode {
		return cloud.Stored(secret)
	}
	return cloud.Ambient()
}

func (a *Auth) googleToken(ctx context.Context, c connectors.Config, secret []byte) (string, error) {
	return a.cloud.GoogleToken(ctx, cacheKey(c, secret), identityOf(c, connectors.AuthServiceAccount, secret))
}

func (a *Auth) azureToken(ctx context.Context, c connectors.Config, secret []byte, scope string) (string, error) {
	return a.cloud.AzureToken(ctx, cacheKey(c, secret), identityOf(c, connectors.AuthAzureClientSecret, secret), scope)
}

func (a *Auth) awsCredentials(ctx context.Context, c connectors.Config, secret []byte) (aws.Credentials, error) {
	return a.cloud.AWSCredentials(ctx, cacheKey(c, secret), identityOf(c, connectors.AuthStatic, secret), c.CloudRegion)
}

func (a *Auth) AWSWorkloadCredentials(ctx context.Context, region string) (aws.Credentials, error) {
	return a.cloud.AWSWorkloadCredentials(ctx, cacheKey(connectors.Config{AuthMode: connectors.AuthDefaultChain, CloudRegion: region}, nil), region)
}

func NewBillingAuth(policy *egress.Policy, client *http.Client, getenv func(string) string) *Auth {
	return newAuth(cloud.Billing(policy, client.Transport, getenv))
}

func (a *Auth) ApplyGoogleBigQuery(ctx context.Context, req *http.Request, mode connectors.AuthMode, secret []byte) (egress.Sensitive, error) {
	if req.URL == nil || req.URL.Scheme != "https" || req.URL.Hostname() != "bigquery.googleapis.com" ||
		req.URL.User != nil || req.URL.Opaque != "" || (req.URL.Port() != "" && req.URL.Port() != "443") {
		return egress.Sensitive{}, connectors.ErrAuthentication
	}
	if mode != connectors.AuthADC && mode != connectors.AuthServiceAccount {
		return egress.Sensitive{}, connectors.ErrCredentialRejected
	}
	token, err := a.googleToken(ctx, connectors.Config{Kind: connectors.KindVertexAI, AuthMode: mode}, secret)
	if err != nil {
		return egress.Sensitive{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var sensitive egress.Sensitive
	sensitive.Add(string(secret), token)
	return sensitive, nil
}
