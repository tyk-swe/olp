package kernel

import (
	"net/http"
	"strings"
)

// semanticHeaders is the request's header set as the semantic binders read it.
// Field lines of one name are one comma-separated list (RFC 9110 section 5.3),
// and the official Go SDK for Anthropic sends each beta as a line of its own,
// so the lines of Anthropic-Beta are folded into one value. The binders refuse
// a repeated semantic header as ambiguous, which stays true of the others: a
// second Anthropic-Version still has no meaning.
func semanticHeaders(header http.Header) http.Header {
	needsCopy := len(header["Anthropic-Beta"]) > 1
	if !needsCopy {
		for _, name := range [...]string{"X-Olp-Cache", "X-Olp-End-User", "X-Olp-Attribution", "X-Olp-Agent-Identity", "X-Olp-Delegating-Key", callerCredentialHeader} {
			if _, ok := header[name]; ok {
				needsCopy = true
				break
			}
		}
	}
	if !needsCopy {
		return header
	}
	out := header.Clone()
	out.Del("X-Olp-Cache")
	out.Del("X-Olp-End-User")
	out.Del("X-Olp-Attribution")
	out.Del("X-Olp-Agent-Identity")
	out.Del("X-Olp-Delegating-Key")
	out.Del(callerCredentialHeader)
	if values := out.Values("Anthropic-Beta"); len(values) > 1 {
		out.Set("Anthropic-Beta", strings.Join(values, ","))
	}
	return out
}
