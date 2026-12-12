package connectors

import (
	"errors"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

func (c Config) RetrievalBackend() string {
	if c.ProfileRevision != ProfileRevision {
		return ""
	}
	switch c.ProfileID {
	case "bedrock-knowledge-bases":
		if c.Kind == KindBedrock {
			return ids.RetrievalBedrock
		}
	case "vertex-rag-engine":
		if c.Kind == KindVertexAI {
			return ids.RetrievalVertex
		}
	case "azure-ai-search":
		if c.Kind == KindAzureAISearch {
			return ids.RetrievalAzure
		}
	}
	return ""
}

func (c Config) retrievalModelValid(model string) bool {
	backend := c.RetrievalBackend()
	if !ids.ValidRetrievalResource(backend, model) {
		return false
	}
	return backend != ids.RetrievalVertex || strings.HasPrefix(model, "projects/"+c.CloudProject+"/locations/"+c.CloudRegion+"/ragCorpora/")
}

func (c Config) RetrievalURL(resource string) (string, error) {
	if !c.retrievalModelValid(resource) {
		return "", errors.New("invalid bound retrieval resource")
	}
	base := strings.TrimRight(c.Endpoint, "/")
	switch c.RetrievalBackend() {
	case ids.RetrievalBedrock:
		return base + "/knowledgebases/" + url.PathEscape(resource) + "/retrieve", nil
	case ids.RetrievalVertex:
		return base + ":retrieveContexts", nil
	case ids.RetrievalAzure:
		return base + "/indexes/" + url.PathEscape(resource) + "/docs/search?api-version=" + url.QueryEscape(c.APIVersion), nil
	}
	return "", errors.New("no retrieval profile")
}

func (e Endpoints) RetrievalProbeURL(c Config, resource string) (string, error) {
	if !c.retrievalModelValid(resource) {
		return "", errors.New("invalid retrieval resource")
	}
	base := strings.TrimRight(c.Endpoint, "/")
	switch c.RetrievalBackend() {
	case ids.RetrievalBedrock:
		runtime, _ := e.bedrock(c.CloudRegion, false)
		if base != bedrockAgentRuntimeOrigin(runtime) {
			return "", errors.New("metadata certification requires the default regional Knowledge Bases endpoint")
		}
		return strings.Replace(base, "://bedrock-agent-runtime.", "://bedrock-agent.", 1) + "/knowledgebases/" + url.PathEscape(resource), nil
	case ids.RetrievalVertex:
		return base + "/ragCorpora/" + url.PathEscape(resource[strings.LastIndex(resource, "/")+1:]), nil
	case ids.RetrievalAzure:
		return base + "/indexes/" + url.PathEscape(resource) + "?api-version=" + url.QueryEscape(c.APIVersion), nil
	}
	return "", errors.New("no retrieval profile")
}
