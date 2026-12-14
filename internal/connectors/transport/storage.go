package transport

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

var blobHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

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
		return len(host) <= 253 && blobHost.MatchString(host)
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
