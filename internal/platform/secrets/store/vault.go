package store

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

func (r *Resolver) vaultToken(ctx context.Context, resource *url.URL) (string, error) {
	// References are writable by API callers; only the operator chooses where
	// the mounted workload JWT may be exchanged. Refuse before opening it.
	origin, err := url.Parse(r.getenv("OLP_VAULT_ADDR"))
	if err != nil || origin.Host == "" || (origin.Scheme != "https" && origin.Scheme != "http") ||
		origin.User != nil || origin.Opaque != "" || (origin.Path != "" && origin.Path != "/") ||
		origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || origin.RawPath != "" ||
		resource == nil || resource.Scheme != origin.Scheme || !strings.EqualFold(resource.Host, origin.Host) {
		return "", ErrUnavailable
	}
	if origin.Scheme == "http" && !r.policy.PermitsPlainHTTP(origin.Hostname()) {
		return "", ErrUnavailable
	}
	role, mount := r.getenv("OLP_VAULT_ROLE"), r.getenv("OLP_VAULT_AUTH_MOUNT")
	if mount == "" {
		mount = "jwt"
	}
	if !clean(role, 128) {
		return "", fmt.Errorf("%w: invalid Vault role", ErrUnavailable)
	}
	for part := range strings.SplitSeq(mount, "/") {
		if !component.MatchString(part) {
			return "", fmt.Errorf("%w: invalid Vault auth mount", ErrUnavailable)
		}
	}
	file, err := os.Open(r.getenv("OLP_VAULT_JWT_FILE"))
	if err != nil {
		return "", fmt.Errorf("%w: cannot open Vault JWT file: %w", ErrUnavailable, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrUnavailable
	}
	jwt, err := io.ReadAll(io.LimitReader(file, 32769))
	if err != nil || len(jwt) > 32768 {
		return "", ErrUnavailable
	}
	defer clear(jwt)
	value := strings.TrimSpace(string(jwt))
	if value == "" || strings.ContainsAny(value, "\x00\r\n\t ") {
		return "", ErrUnavailable
	}
	endpoint := *resource
	endpoint.Path = "/v1/auth/" + mount + "/login"
	var output struct {
		Auth struct {
			Token string `json:"client_token"`
		} `json:"auth"`
	}
	if err := requestJSON(ctx, r.vaultClient, http.MethodPost, endpoint.String(), nil, map[string]string{"role": role, "jwt": value}, &output); err != nil {
		return "", err
	}
	if !clean(output.Auth.Token, 4096) {
		return "", ErrUnavailable
	}
	return output.Auth.Token, nil
}
