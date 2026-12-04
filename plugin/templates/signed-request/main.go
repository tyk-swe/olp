// Build as a WASI reactor:
// GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -buildmode=c-shared -o plugin.wasm .
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"time"

	"github.com/tyk-swe/olp/plugin"
)

const api = "https://api.example.com/v1"

var now = time.Now

type signedRequest struct{}

func init() { plugin.Register(signedRequest{}) }

func main() {}

func (signedRequest) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:        "signed-request",
		Version:     "0.1.0",
		Description: "Chat Completions authenticated by an HMAC request signature.",
		Origins:     []string{"https://api.example.com"},
		Profiles: []plugin.Profile{{
			ID: "signed-chat", Label: "Chat Completions, signed requests", Dialect: "openai-chat",
			Hosting: plugin.Hosting{Address: api},
			Signing: true,
		}},
	}
}

func (signedRequest) Sign(_ context.Context, r plugin.SignRequest) (plugin.SignResult, error) {
	keyID, secret, ok := strings.Cut(r.Credential, ":")
	if !ok || keyID == "" || secret == "" {
		return plugin.SignResult{}, &plugin.Error{Code: plugin.CodeInvalidRequest, Message: "Store the credential as KEY_ID:SECRET."}
	}
	date := now().UTC().Format("20060102T150405Z")
	canonical, err := canonicalRequest(r.Method, r.URL, date, r.Body)
	if err != nil {
		return plugin.SignResult{}, err
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(canonical))
	return plugin.SignResult{Headers: map[string]string{
		"X-Api-Key-Id":    keyID,
		"X-Api-Date":      date,
		"X-Api-Signature": hex.EncodeToString(mac.Sum(nil)),
	}}, nil
}

func canonicalRequest(method, rawURL, date string, body []byte) (string, error) {
	target, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return strings.Join([]string{method, target.EscapedPath(), target.Query().Encode(), date, hex.EncodeToString(digest[:])}, "\n"), nil
}
