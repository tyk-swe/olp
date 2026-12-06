package unary

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

const (
	maxWireQueryParams = 32
	maxWireQueryValue  = 2048
	maxWireURL         = 8192
	pollLocationHeader = "Operation-Location"
)

func validateWireQuery(query url.Values) error {
	if len(query) > maxWireQueryParams {
		return operations.Error("fidelity_protocol_violation", "/transport", "bounded_query", "The wire query is too large.")
	}
	for name, values := range query {
		if name == "" || len(name) > 128 || len(values) == 0 || len(values) > 8 {
			return operations.Error("fidelity_protocol_violation", "/transport", "bounded_query", "The wire query is too large.")
		}
		for _, value := range values {
			if len(value) > maxWireQueryValue || strings.ContainsAny(value, "\r\n\x00") {
				return operations.Error("fidelity_protocol_violation", "/transport", "bounded_query", "The wire query is too large.")
			}
		}
	}
	if len(query.Encode()) > maxWireURL {
		return operations.Error("fidelity_protocol_violation", "/transport", "bounded_query", "The wire query is too large.")
	}
	return nil
}

func (p *Plan) PollLocation(submit string, header http.Header) (string, error) {
	raw := header.Get(pollLocationHeader)
	if raw == "" || len(raw) > maxWireURL {
		return "", operations.Error("fidelity_protocol_violation", "/transport", "poll_location", "The polling location is missing or too large.")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawFragment != "" {
		return "", operations.Error("fidelity_protocol_violation", "/transport", "poll_location", "The polling location is invalid.")
	}
	base, err := url.Parse(submit)
	if err != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		return "", operations.Error("fidelity_protocol_violation", "/transport", "poll_location_origin", "The polling location leaves the bound provider origin.")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", operations.Error("fidelity_protocol_violation", "/transport", "poll_location", "The polling location is invalid.")
	}
	return raw, nil
}

func (p *Plan) PollState(body []byte) (operations.PollState, error) {
	transport, ok := p.template.codec.Transport.(operations.PollTransport)
	if !ok || transport.Poll == nil {
		return "", operations.Error("fidelity_protocol_violation", "/transport", "poll_reading", "The dialect has no polling reading.")
	}
	doc, err := oif.ParseJSON(body, oif.Limits{MaxBytes: maxBodyBytes})
	if err != nil {
		return "", operations.Violation("/result", "Native result is malformed or exceeds its declared bounds.")
	}
	return transport.Poll(doc)
}

func (p *Plan) CancelPoll(pollURL string) (string, string, bool) {
	transport, ok := p.template.codec.Transport.(operations.PollTransport)
	if !ok || transport.CancelPoll == nil {
		return "", "", false
	}
	return transport.CancelPoll(pollURL)
}
