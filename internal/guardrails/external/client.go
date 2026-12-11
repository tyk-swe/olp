package external

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/tyk-swe/olp/internal/guardrails/vendor"
)

type Client struct{ HTTP *http.Client }

func (c Client) Send(request *http.Request) ([]byte, int, error) {
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = response.Body.Close() }()
	status := response.StatusCode
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, status, nil
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(raw) > limit || !json.Valid(raw) {
		return nil, status, errors.New("invalid guardrail response")
	}
	return raw, status, nil
}

func (Client) SignBedrock(request *http.Request, body []byte, region string, credential vendor.Credential) error {
	credentials := aws.Credentials{AccessKeyID: credential.AccessKeyID, SecretAccessKey: credential.SecretAccessKey, SessionToken: credential.SessionToken}
	hash := sha256.Sum256(body)
	return v4.NewSigner().SignHTTP(request.Context(), credentials, request, hex.EncodeToString(hash[:]), "bedrock", region, time.Now())
}
