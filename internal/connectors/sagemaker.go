package connectors

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var sagemakerName = regexp.MustCompile(`^[a-zA-Z0-9](-*[a-zA-Z0-9])*$`)

func sagemakerModelValid(model string) bool {
	parts := strings.Split(model, "/")
	if len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		if len(part) > 63 || !sagemakerName.MatchString(part) {
			return false
		}
	}
	return true
}

func (e Endpoints) sageMakerEndpoint(region string) (string, error) {
	return e.awsEndpoint("runtime.sagemaker", "SageMaker AI Runtime", region)
}

func (e Endpoints) PollyEndpoint(region string) (string, error) {
	return e.awsEndpoint("polly", "Amazon Polly", region)
}

func (e Endpoints) awsEndpoint(host, service, region string) (string, error) {
	bedrock, err := e.bedrock(region, false)
	if err != nil {
		return "", err
	}
	domain, ok := strings.CutPrefix(bedrock, "https://bedrock-runtime."+region+".")
	if !ok || domain == "" || strings.Contains(domain, "/") {
		return "", fmt.Errorf("AWS region %s has no %s endpoint", region, service)
	}
	return "https://" + host + "." + region + "." + domain, nil
}

func sagemakerURL(base string, encodedWire wire.Format, model string) (string, error) {
	if encodedWire != wire.Chat {
		return "", errors.New("SageMaker endpoints serve the Chat Completions schema only")
	}
	endpoint, component, shared := strings.Cut(model, "/")
	path := "/endpoints/" + endpoint
	if shared {
		path += "/inference-components/" + component
	}
	return base + path + "/openai/v1/chat/completions", nil
}

func sagemakerBody(body []byte) []byte {
	return rewriteObject(body, func(fields map[string]json.RawMessage) {
		fields["model"] = json.RawMessage(`""`)
	})
}

func rewriteObject(body []byte, edit func(fields map[string]json.RawMessage)) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return body
	}
	edit(fields)
	out, err := json.Marshal(fields)
	if err != nil {
		return body
	}
	return out
}

func (c Config) Rejection(status int, body []byte) (int, []byte) {
	if c.Kind != KindSageMaker || status != http.StatusFailedDependency {
		return status, body
	}
	var modelError struct {
		OriginalStatusCode int
		OriginalMessage    string
	}
	if json.Unmarshal(body, &modelError) != nil || modelError.OriginalStatusCode < 400 || modelError.OriginalStatusCode > 599 {
		return status, body
	}
	return modelError.OriginalStatusCode, []byte(modelError.OriginalMessage)
}
