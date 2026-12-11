package transport

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func storageDestination(endpoint *url.URL, kind connectors.Kind) bool {
	if endpoint == nil {
		return false
	}
	if endpoint.Scheme != "https" || endpoint.User != nil || endpoint.Opaque != "" ||
		(endpoint.Port() != "" && endpoint.Port() != "443") {
		return false
	}
	host := strings.ToLower(endpoint.Hostname())
	switch kind {
	case "gcs":
		return host == "storage.googleapis.com" || strings.HasSuffix(host, ".storage.googleapis.com") &&
			strings.TrimSuffix(host, ".storage.googleapis.com") != ""
	case "azure_blob":
		account, found := strings.CutSuffix(host, ".blob.core.windows.net")
		if !found || len(account) < 3 || len(account) > 24 {
			return false
		}
		for _, c := range account {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
				return false
			}
		}
		return true
	}
	return false
}

func (a *Auth) ApplyGoogleStorage(ctx context.Context, req *http.Request, mode connectors.AuthMode, secret []byte) (egress.Sensitive, error) {
	if !storageDestination(req.URL, "gcs") {
		return egress.Sensitive{}, connectors.ErrAuthentication
	}
	if mode != connectors.AuthADC && mode != connectors.AuthServiceAccount {
		return egress.Sensitive{}, connectors.ErrCredentialRejected
	}
	token, err := a.googleToken(ctx, connectors.Config{Kind: "gcs", AuthMode: mode}, secret)
	if err != nil {
		return egress.Sensitive{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var sensitive egress.Sensitive
	sensitive.Add(string(secret), token)
	return sensitive, nil
}
