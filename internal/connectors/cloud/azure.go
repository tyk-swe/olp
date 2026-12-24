package cloud

import (
	"context"
	"net/http"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func (s *Source) AzureToken(ctx context.Context, key Key, credential Credential, scope string) (string, error) {
	if cached, ok := s.azureTokens.get(key); ok && cached.Token != "" && cached.ExpiresOn.After(time.Now().Add(earlyRefresh)) {
		return cached.Token, nil
	}
	entra, err := s.entraCredential(ctx, key, credential)
	if err != nil {
		return "", err
	}
	return doFlight(ctx, &s.azureTokenFlight, key, func(flightCtx context.Context) (string, error) {
		if cached, ok := s.azureTokens.get(key); ok && cached.Token != "" && cached.ExpiresOn.After(time.Now().Add(earlyRefresh)) {
			return cached.Token, nil
		}
		token, err := entra.GetToken(flightCtx, policy.TokenRequestOptions{Scopes: []string{scope}})
		if err != nil {
			return "", exchangeFailure(err)
		}
		s.azureTokens.put(key, token)
		return token.Token, nil
	})
}

func (s *Source) entraCredential(ctx context.Context, key Key, credential Credential) (azcore.TokenCredential, error) {
	if cached, ok := s.azureCredentials.get(key); ok {
		return cached, nil
	}
	if credential.stored {
		if _, err := parseAzureStoredCredential(credential.secret); err != nil {
			return nil, ErrRejected
		}
	}
	return doFlight(ctx, &s.azureCredFlight, key, func(context.Context) (azcore.TokenCredential, error) {
		if cached, ok := s.azureCredentials.get(key); ok {
			return cached, nil
		}
		entra, err := s.azureCredential(credential)
		if err != nil {
			return nil, ErrRejected
		}
		s.azureCredentials.put(key, entra)
		return entra, nil
	})
}

type azureApplicationCredential struct {
	TenantID     string `json:"tenant_id"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

func parseAzureStoredCredential(secret []byte) (azureApplicationCredential, error) {
	var application azureApplicationCredential
	if len(secret) > storedLimit || oif.DecodeStrict(secret, &application) != nil ||
		!printable(application.TenantID, 1, 128) || !printable(application.ClientID, 1, 128) ||
		!printable(application.ClientSecret, 1, 1024) {
		return azureApplicationCredential{}, ErrRejected
	}
	return application, nil
}

func entraCredentials(transport http.RoundTripper) func(Credential) (azcore.TokenCredential, error) {
	options := azcore.ClientOptions{Transport: client(transport)}
	return func(credential Credential) (azcore.TokenCredential, error) {
		if !credential.stored {
			return azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{ClientOptions: options})
		}
		application, err := parseAzureStoredCredential(credential.secret)
		if err != nil {
			return nil, ErrRejected
		}
		return azidentity.NewClientSecretCredential(application.TenantID, application.ClientID, application.ClientSecret,
			&azidentity.ClientSecretCredentialOptions{ClientOptions: options})
	}
}
