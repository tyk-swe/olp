package codecloak

import (
	"bytes"
	"net/http"
)

func (e *Engine) Cloak(input RequestInput) (CloakedRequest, error) {
	engine := e
	if engine == nil {
		engine = NewEngine(nil)
	}
	switch input.Profile {
	case "", ProfileNone:
		return passthroughRequest(input), nil
	case ProfileClaudeCodeCLI:
		return engine.cloakClaude(input)
	case ProfileCodexCLI:
		return engine.cloakCodex(input)
	case ProfileAntigravity:
		return engine.cloakAntigravity(input)
	case ProfileOpenCodeCLI:
		return engine.cloakOpenCode(input)
	case ProfileKimiCode:
		return engine.cloakKimi(input)
	case ProfileZhipuGLM:
		return engine.cloakZhipuGLM(input)
	case ProfileQwenPlan:
		return engine.cloakGenericPlan(input)
	case ProfileMiniMaxPlan:
		return engine.cloakGenericPlan(input)
	default:
		return passthroughRequest(input), nil
	}
}

func passthroughRequest(input RequestInput) CloakedRequest {
	headers := make(http.Header)
	if input.Headers != nil {
		headers = input.Headers.Clone()
	}
	return CloakedRequest{
		Headers: headers,
		Query:   input.Query,
		Body:    bytes.Clone(input.Body),
	}
}

func (c CloakedRequest) ApplyWireHeaderCasing(headers http.Header) {
	applyWireHeaderCasing(headers, c.wireHeaders)
}

func applyWireHeaderCasing(headers http.Header, wireMap map[string]string) {
	if headers == nil || len(wireMap) == 0 {
		return
	}
	for headerKey, wire := range wireMap {
		values, ok := headers[headerKey]
		if !ok {
			continue
		}
		delete(headers, headerKey)
		headers[wire] = values
	}
}

func getHeaderCI(headers http.Header, name string) string {
	if headers == nil {
		return ""
	}
	if v := headers.Get(name); v != "" {
		return v
	}
	for k, vs := range headers {
		if len(vs) > 0 && equalFoldASCII(k, name) {
			return vs[0]
		}
	}
	return ""
}

func getHeaderValuesCI(headers http.Header, name string) []string {
	if headers == nil {
		return nil
	}
	var out []string
	for k, vs := range headers {
		if equalFoldASCII(k, name) {
			out = append(out, vs...)
		}
	}
	return out
}

func delHeaderCI(headers http.Header, name string) {
	for k := range headers {
		if equalFoldASCII(k, name) {
			delete(headers, k)
		}
	}
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
