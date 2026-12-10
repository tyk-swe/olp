package ingress

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
)

type endUserIdentityKey struct{}

// A second authorization check on the same request must not reread a body
// already consumed by its protocol parser. Only the digest is retained here.
type endUserIdentity struct{ key, project, digest string }

// AuthenticateRequest binds an authenticated caller to its declared end-user
// source. The cached authority is copied; only the digest escapes the request.
func (g *Gate) IdentifyEndUser(r *http.Request, authority keyauthority.Authority) (keyauthority.Authority, *fault.Error) {
	if authority.TaskCapability != nil || authority.WorkloadIssuerID != nil && authority.EndUserDigest != "" {
		return authority, nil
	}
	if authority.Policy.EndUserSource == nil {
		if authority.ProjectEndUserPolicy != nil || authority.Policy.EndUserPolicy != nil {
			return keyauthority.Authority{}, fault.InvalidRequest("end_user_source_required", "This key must configure an end-user identifier source before using an end-user policy.", nil)
		}
		return authority, nil
	}
	identifier := ""
	switch *authority.Policy.EndUserSource {
	case "header":
		digest, failure := consumer.HeaderEndUserDigest(g.auth, r, authority)
		if failure != nil {
			if failure.Status == http.StatusBadRequest {
				return keyauthority.Authority{}, fault.InvalidRequest(failure.Code, failure.Message, nil)
			}
			return keyauthority.Authority{}, fault.ServerError(failure.Status, failure.Code, failure.Message)
		}
		return authority.WithRequestContext(authority.Attribution, digest), nil
	case "native":
		project := ""
		if authority.ProjectID != nil {
			project = *authority.ProjectID
		}
		if identity, ok := r.Context().Value(endUserIdentityKey{}).(endUserIdentity); ok && identity.key == authority.ID && identity.project == project {
			return authority.WithRequestContext(authority.Attribution, identity.digest), nil
		}
		// Native identification is defined only for JSON OpenAI and Anthropic
		// bodies. Other surfaces must use the header source.
		if surface := fault.RequestSurface(r); surface == "openai" || surface == "anthropic" {
			encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
			original := r.Body
			var encodedWire bytes.Buffer
			if encoding != "" && encoding != "identity" {
				r.Body = io.NopCloser(io.TeeReader(original, &encodedWire))
			}
			body, err := g.ReadBody(r)
			_ = original.Close()
			if err != nil {
				return keyauthority.Authority{}, err
			}
			if measured, ok := original.(*MeasuredBody); ok {
				measured.Decoded = int64(len(body))
			}
			wireBytes := body
			if encoding != "" && encoding != "identity" {
				wireBytes = encodedWire.Bytes()
			}
			r.Body = &replayedBody{Reader: bytes.NewReader(wireBytes), decoded: body}
			r.ContentLength = int64(len(wireBytes))
			identifier = nativeEndUser(body, surface)
		}
	}
	if !keyauthority.ValidEndUserIdentifier(identifier) {
		return keyauthority.Authority{}, fault.InvalidRequest("invalid_end_user", "Provide an end-user machine token of 1–128 characters in the key's configured source.", nil)
	}
	digester, ok := g.auth.(interface{ EndUserDigest(*string, string) string })
	if !ok {
		return keyauthority.Authority{}, fault.ServerError(http.StatusServiceUnavailable, "authority_unavailable", "End-user identity is unavailable.")
	}
	current := authority.WithRequestContext(authority.Attribution, digester.EndUserDigest(authority.ProjectID, identifier))
	if *authority.Policy.EndUserSource == "native" {
		identity := endUserIdentity{key: current.ID, digest: current.EndUserDigest}
		if authority.ProjectID != nil {
			identity.project = *authority.ProjectID
		}
		*r = *r.WithContext(context.WithValue(r.Context(), endUserIdentityKey{}, identity))
	}
	return current, nil
}

func nativeEndUser(body []byte, surface string) string {
	document, err := ParseObjectRequest(body, oif.Limits{})
	if err != nil {
		return ""
	}
	path := "/safety_identifier"
	if surface == "anthropic" {
		path = "/metadata/user_id"
	}
	value, present := document.Lookup(path)
	if !present && surface == "openai" {
		value, _ = document.Lookup("/user")
	}
	identifier, _ := value.Text()
	return identifier
}
