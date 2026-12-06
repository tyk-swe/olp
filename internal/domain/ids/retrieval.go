package ids

import "regexp"

const (
	RetrievalBedrock = "bedrock_knowledge_base"
	RetrievalVertex  = "vertex_rag"
	RetrievalAzure   = "azure_ai_search"
)

var (
	knowledgeBaseID = regexp.MustCompile(`^[A-Za-z0-9]{10}$`)
	corpusName      = regexp.MustCompile(`^projects/[A-Za-z0-9_-]+/locations/[a-z0-9-]+/ragCorpora/[A-Za-z0-9_-]+$`)
	searchIndexName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)
)

func ValidRetrievalResource(backend, resource string) bool {
	switch backend {
	case RetrievalBedrock:
		return knowledgeBaseID.MatchString(resource)
	case RetrievalVertex:
		return corpusName.MatchString(resource)
	case RetrievalAzure:
		return searchIndexName.MatchString(resource)
	}
	return false
}
