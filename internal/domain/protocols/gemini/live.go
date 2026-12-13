package gemini

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

type LiveSetup struct {
	Source oif.Document
	Model  string
}

func ParseLiveSetup(data []byte, maxBytes int) (LiveSetup, error) {
	if maxBytes < 1 || len(data) > maxBytes {
		return LiveSetup{}, errors.New("Gemini Live setup exceeds byte limit")
	}
	doc, err := oif.ParseJSON(data, oif.Limits{MaxBytes: maxBytes + 2048})
	if err != nil || doc.Root().Kind() != oif.Object || len(doc.Root().Members()) != 1 {
		return LiveSetup{}, errors.New("Gemini Live must begin with one setup object")
	}
	setup, ok := doc.Root().Lookup("setup")
	if !ok || setup.Kind() != oif.Object {
		return LiveSetup{}, errors.New("Gemini Live must begin with setup")
	}
	model, ok := stringField(setup, "model")
	trimmedModel := strings.TrimPrefix(model, "models/")
	if !ok || trimmedModel == "" || len(trimmedModel) > 128 {
		return LiveSetup{}, errors.New("Gemini Live setup model must name a route")
	}
	for _, aliases := range [][]string{{"generationConfig", "generation_config"}, {"realtimeInputConfig", "realtime_input_config"}, {"sessionResumption", "session_resumption"}} {
		if _, a := setup.Lookup(aliases[0]); a {
			if _, b := setup.Lookup(aliases[1]); b {
				return LiveSetup{}, errors.New("Gemini Live setup has ambiguous field aliases")
			}
		}
	}
	for _, name := range []string{"sessionResumption", "session_resumption"} {
		if state, ok := setup.Lookup(name); ok && state.Kind() == oif.Object {
			if _, hasHandle := state.Lookup("handle"); hasHandle {
				return LiveSetup{}, errors.New("Gemini Live session resumption requires an authorized resource mapping")
			}
		}
	}
	return LiveSetup{Source: doc, Model: strings.TrimPrefix(model, "models/")}, nil
}

func (s LiveSetup) BindModel(model string) ([]byte, error) {
	doc, err := oif.Apply(s.Source, []oif.Change{{Pointer: "/setup/model", Value: quoted("models/" + strings.TrimPrefix(model, "models/")), Origin: oif.IdentityBinding, Reason: "qualified Gemini Live serving model"}})
	if err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

func ValidateLiveClientFrame(data []byte, maxBytes int) error {
	doc, err := oif.ParseJSON(data, oif.Limits{MaxBytes: maxBytes})
	if err != nil || doc.Root().Kind() != oif.Object || len(doc.Root().Members()) != 1 {
		return errors.New("Gemini Live frame must carry one client message")
	}
	for _, pair := range [][]string{{"clientContent", "client_content"}, {"realtimeInput", "realtime_input"}, {"toolResponse", "tool_response"}} {
		for _, name := range pair {
			if value, ok := doc.Root().Lookup(name); ok && value.Kind() == oif.Object {
				return nil
			}
		}
	}
	return errors.New("Gemini Live client frame has no supported message")
}

type LiveUsage struct {
	Input             *int64            `json:"promptTokenCount"`
	Output            *int64            `json:"responseTokenCount"`
	Candidates        *int64            `json:"candidatesTokenCount"`
	Cached            *int64            `json:"cachedContentTokenCount"`
	Thoughts          *int64            `json:"thoughtsTokenCount"`
	ToolUse           *int64            `json:"toolUsePromptTokenCount"`
	Total             *int64            `json:"totalTokenCount"`
	PromptDetails     []LiveUsageDetail `json:"promptTokensDetails"`
	CacheDetails      []LiveUsageDetail `json:"cacheTokensDetails"`
	ResponseDetails   []LiveUsageDetail `json:"responseTokensDetails"`
	CandidatesDetails []LiveUsageDetail `json:"candidatesTokensDetails"`
}

type LiveUsageDetail struct {
	Modality   string `json:"modality"`
	TokenCount int64  `json:"tokenCount"`
}

type LiveServerFrame struct {
	Source        oif.Document
	Kind          string
	TurnComplete  bool
	SearchQueries int64
	Usage         *LiveUsage
}

func ValidateLiveServerFrame(data []byte, maxBytes int) error {
	_, err := ObserveLiveServerFrame(data, maxBytes)
	return err
}

func ObserveLiveServerFrame(data []byte, maxBytes int) (LiveServerFrame, error) {
	doc, err := oif.ParseJSON(data, oif.Limits{MaxBytes: maxBytes, AllowDuplicateKeys: true})
	if err != nil || doc.Root().Kind() != oif.Object {
		return LiveServerFrame{}, errors.New("Gemini Live server frame must be a bounded JSON object")
	}
	observation := LiveServerFrame{Source: doc}
	principals := 0
	members := doc.Root().Members()
	for _, member := range members {
		if member.Name == "usageMetadata" {
			if member.Value.Kind() != oif.Object {
				return LiveServerFrame{}, errors.New("Gemini Live usage metadata must be an object")
			}
			var u LiveUsage
			if json.Unmarshal(member.Value.Bytes(), &u) == nil {
				if u.Output == nil {
					u.Output = u.Candidates
				}
				if len(u.ResponseDetails) == 0 {
					u.ResponseDetails = u.CandidatesDetails
				}
				if validLiveUsage(u) {
					observation.Usage = &u
				}
			}
			continue
		}
		switch member.Name {
		case "setupComplete", "serverContent", "toolCall", "toolCallCancellation", "sessionResumptionUpdate", "goAway", "error":
			if member.Value.Kind() != oif.Object {
				return LiveServerFrame{}, errors.New("Gemini Live principal event must be an object")
			}
			observation.Kind = member.Name
			if member.Name == "serverContent" {
				complete, present := member.Value.Lookup("turnComplete")
				observation.TurnComplete = present && complete.Kind() == oif.Boolean && complete.Raw() == "true"
				observation.SearchQueries = searchQueries(member.Value)
			}
			principals++
		default:
			if observation.Kind == "" {
				observation.Kind = member.Name
			}
		}
	}
	if principals > 1 || len(members) == 0 {
		return LiveServerFrame{}, errors.New("Gemini Live server frame must carry one principal event")
	}
	return observation, nil
}

func searchQueries(content oif.Value) int64 {
	grounding, ok := content.Lookup("groundingMetadata")
	if !ok {
		return 0
	}
	queries, ok := grounding.Lookup("webSearchQueries")
	if !ok {
		return 0
	}
	return int64(len(queries.Elements()))
}

func SearchToolCalls(queries int64) map[string]int64 {
	if queries == 0 {
		return nil
	}
	return map[string]int64{"google_search_query": queries, "google_search_prompt": 1}
}

func validLiveUsage(u LiveUsage) bool {
	if u.Input == nil || u.Output == nil {
		return false
	}
	for _, value := range []*int64{u.Input, u.Output, u.Candidates, u.Cached, u.Thoughts, u.ToolUse, u.Total} {
		if value != nil && *value < 0 {
			return false
		}
	}
	for _, detail := range [][]LiveUsageDetail{u.PromptDetails, u.CacheDetails, u.ResponseDetails} {
		for _, entry := range detail {
			if entry.TokenCount < 0 {
				return false
			}
		}
	}
	return u.Cached == nil || *u.Cached <= *u.Input
}
