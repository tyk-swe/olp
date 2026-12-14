package code

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func targetCodec(target wire.Format) (string, string) {
	switch target {
	case wire.Anthropic:
		return "anthropic", "anthropic"
	case wire.Gemini:
		return "gemini", "google"
	default:
		return "openai", "openai"
	}
}

const anthropicMessagesVersion = "2023-06-01"

func targetDefaults(a *codeAttempt, request *wire.Request, target wire.Format) protocols.Object {
	if target != wire.Anthropic || request.Field("max_output_tokens") != nil || request.Field("max_tokens") != nil || request.Field("max_completion_tokens") != nil {
		return nil
	}
	return protocols.Object{"max_tokens": json.RawMessage(strconv.FormatInt(messagesOutputLimit(a.config, a.model), 10))}
}

func upstreamEnvelope(a *codeAttempt, request *wire.Request, target wire.Format, encoded []byte) ([]byte, string, error) {
	switch target {
	case wire.Responses:
		if adapter.IsRunner(a.adapter) {
			return encoded, "", nil
		}
		doc, err := oif.ParseJSON(encoded, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			return nil, "", err
		}
		input, _ := doc.Lookup("/input")
		roles := slices.Collect(func(yield func(oif.Change) bool) {
			for i, item := range input.Elements() {
				role, _ := item.Lookup("role")
				if role.Raw() == `"system"` && !yield(mappedField(fmt.Sprintf("/input/%d/role", i), `"developer"`)) {
					return
				}
			}
		})
		changes := slices.Concat([]oif.Change{mappedField("/stream", "true"), mappedField("/store", "false"), mappedField("/instructions", `""`)}, roles)
		result, applyErr := oif.Apply(doc, changes)
		return result.Bytes(), "", applyErr
	case wire.Gemini:
		if a.endpoint.Target == adapter.TargetGemini {
			return encoded, "", nil
		}
		if a.auth.ProjectID == "" {
			return nil, "", code.Refuse(422, "code_translation_unsupported_semantics")
		}
		body, err := json.Marshal(struct {
			Project string          `json:"project"`
			Model   string          `json:"model"`
			Request json.RawMessage `json:"request"`
		}{a.auth.ProjectID, a.model, encoded})
		if request.Stream {
			return body, "alt=sse", err
		}
		return body, "", err
	default:
		return encoded, "", nil
	}
}
