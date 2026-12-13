package kernel

import (
	"cmp"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
)

func (run attemptRun) reasoning(prepared generationRequest) (oif.Document, *reasoning.Session, error) {
	x := run.x
	caller := x.model.generation.parsed
	switch caller.Family {
	case wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiStream, wire.AnthropicCount, wire.InputTokens, wire.GeminiCount:
	default:
		return prepared.document, nil, nil
	}
	if prepared.plan != nil {
		return prepared.document, nil, nil
	}
	serving := prepared.config.ServingIdentity(run.provider.ID, run.provider.RevisionID, run.target.UpstreamModel)
	account := cmp.Or(serving.PrincipalID, run.slot.ID+"/"+ptr.Value(run.slot.CredentialID)+"/"+strconv.Itoa(ptr.Value(run.slot.CredentialVersion)))
	if x.IsCallerCredential(run.provider) || x.lineage.origin != "" {
		account = ""
	}
	headers := x.Input.semantics.semanticHeaders
	owner := reasoning.Owner{
		Client: caller.Family, Upstream: prepared.wire, Route: x.Plan.named().ID, Key: x.Caller.keyID, EndUser: x.Caller.endUserDigest,
		Serving: serving, Account: account, Vendor: prepared.config.VendorID,
		Organization: headers.Get("OpenAI-Organization"), Project: headers.Get("OpenAI-Project"),
	}
	limit := int(run.server.Config.MaxResponseBytes)
	if caller.Stream {
		limit = int(run.server.Config.MaxEventBytes)
	}
	return reasoning.Prepare(run.server.services.Digester, owner, caller.OIF().Document(), prepared.document, headers, limit, func(reason string) {
		run.server.services.Business.ReasoningDropped(x.Plan.named().Slug, reason)
	})
}
