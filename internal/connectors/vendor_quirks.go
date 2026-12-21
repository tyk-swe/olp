package connectors

import (
	"errors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"golang.org/x/net/http/httpguts"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const maxBetaBytes = 2048

func CallerHeadersNeedNormalization(header http.Header) bool {
	return len(header["Anthropic-Beta"]) > 1
}

func NormalizeCallerHeaders(header http.Header) {
	if values := header.Values("Anthropic-Beta"); len(values) > 1 {
		header.Set("Anthropic-Beta", strings.Join(values, ","))
	}
}

func HasTransformedCallerHeaders(family wire.Format, header http.Header) bool {
	return isAnthropicSource(family) && len(header.Values("Anthropic-Beta")) > 0
}

func parseBetaHeader(header http.Header) (beta string, ok bool) {
	beta = strings.Join(header.Values("Anthropic-Beta"), ",")
	return beta, len(beta) <= maxBetaBytes && httpguts.ValidHeaderFieldValue(beta)
}

func isAnthropicSource(family wire.Format) bool {
	return family == wire.Anthropic || family == wire.AnthropicCount
}

func mergeBetas(cfg Config, caller string) (beta string, ok bool) {
	published, has := cfg.SemanticHeader("Anthropic-Beta")
	if !has || strings.TrimSpace(published) == "" {
		return caller, true
	}
	var joined []string
	for _, list := range [...]string{published, caller} {
		for entry := range strings.SplitSeq(list, ",") {
			if entry = strings.TrimSpace(entry); entry != "" && !slices.Contains(joined, entry) {
				joined = append(joined, entry)
			}
		}
	}
	beta = strings.Join(joined, ",")
	return beta, len(beta) <= maxBetaBytes
}

func CheckTransformedCallerHeaders(sourceFamily wire.Format, semanticHeaders http.Header, targets []Config) (param, message string) {
	if !HasTransformedCallerHeaders(sourceFamily, semanticHeaders) {
		return "", ""
	}
	if !slices.ContainsFunc(targets, func(cfg Config) bool { return cfg.TakesAnthropicBeta() }) {
		return "", ""
	}
	caller, ok := parseBetaHeader(semanticHeaders)
	if !ok {
		return "anthropic-beta", "The Anthropic-Beta header must be a valid header value of at most 2048 bytes."
	}
	for _, cfg := range targets {
		if !cfg.TakesAnthropicBeta() {
			continue
		}
		if _, ok := mergeBetas(cfg, caller); !ok {
			return "anthropic-beta", "The Anthropic-Beta header, with the betas a provider of the route publishes, must be at most 2048 bytes."
		}
	}
	return "", ""
}

func (cfg Config) WithTransformedCallerHeaders(sourceFamily, encodedWire wire.Format, semanticHeaders http.Header) Config {
	if encodedWire != sourceFamily || !isAnthropicSource(sourceFamily) || len(semanticHeaders.Values("Anthropic-Beta")) == 0 || !cfg.TakesAnthropicBeta() {
		return cfg
	}
	caller, ok := parseBetaHeader(semanticHeaders)
	if !ok || caller == "" {
		return cfg
	}
	beta, ok := mergeBetas(cfg, caller)
	if !ok {
		return cfg
	}
	return cfg.WithSemanticHeader("Anthropic-Beta", beta)
}

const GeminiLiveMethod = "google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"

var geminiInteractionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,511}$`)

func geminiLifecycleBase(c Config, hosting string) (string, error) {
	if err := c.ValidateProfile(); err != nil || c.Hosting() != hosting {
		return "", errors.New("provider profile does not support this Gemini lifecycle")
	}
	base, ok := bareEndpoint(c)
	if !ok {
		return "", errors.New("Gemini lifecycle endpoint must be an absolute URL without a query or fragment")
	}
	return base, nil
}

func (c Config) InteractionsURL(id, action string) (string, error) {
	base, err := geminiLifecycleBase(c, "direct-gemini-interactions")
	if err != nil {
		return "", err
	}
	if id == "" {
		if action != "" {
			return "", errors.New("interaction action requires an ID")
		}
		return base + "/interactions", nil
	}
	if !geminiInteractionID.MatchString(id) {
		return "", errors.New("invalid Gemini interaction ID")
	}
	path := base + "/interactions/" + url.PathEscape(id)
	switch action {
	case "":
		return path, nil
	case "cancel":
		return path + "/cancel", nil
	default:
		return "", errors.New("unsupported Gemini interaction action")
	}
}

func (c Config) GeminiLiveURL() (string, error) {
	base, err := geminiLifecycleBase(c, "direct-gemini-live")
	if err != nil {
		return "", err
	}
	socket, ok := websocketURL(strings.TrimSuffix(base, "/v1beta"))
	if !ok {
		return "", errors.New("Gemini Live endpoint requires HTTP(S) hosting")
	}
	return socket + "/ws/" + GeminiLiveMethod, nil
}
