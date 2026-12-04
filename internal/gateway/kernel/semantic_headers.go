package kernel

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/anthropicbeta"
)

func semanticHeaders(header http.Header) http.Header {
	needsCopy := anthropicbeta.NeedsFold(header)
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
	anthropicbeta.FoldHeader(out)
	return out
}
