package rerank

import (
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func Mappings() []operations.Mapping {
	return []operations.Mapping{{
		Source:   oif.Identity{ID: "rerank", Revision: operations.Revision},
		Target:   oif.Identity{ID: "voyage-rerank", Revision: operations.Revision},
		Lower:    lowerRerank,
		Project:  projectRerank,
		Evidence: "qualified-rerank-voyage-selection/1",
	}}
}

func mappingChange(pointer, value string) oif.Change {
	return oif.Change{Pointer: pointer, Value: value, Origin: oif.QualifiedMapping, Reason: "registered equivalent native control"}
}

func remove(pointer string) oif.Change {
	return oif.Change{Pointer: pointer, Remove: true, Origin: oif.QualifiedMapping, Reason: "registered native control location mapping"}
}

func lowerRerank(request oif.Request, _ oif.View) (oif.Document, []oif.Provenance, error) {
	changes := []oif.Change{}
	for _, member := range request.Document().Root().Members() {
		switch member.Name {
		case "model", "query", "documents", "return_documents", "truncation":
		case "top_n":
			changes = append(changes, remove("/top_n"), mappingChange("/top_k", member.Value.Raw()))
		default:
			return oif.Document{}, nil, operations.Invalid("/request", "A source control has no qualified target rerank mapping.")
		}
	}
	for i, document := range operations.Member(request.Document().Root(), "documents").Elements() {
		if document.Kind() != oif.String {
			return oif.Document{}, nil, operations.Invalid("/documents/"+strconv.Itoa(i), "The target mapping cannot preserve structured document identity.")
		}
	}
	doc, err := oif.Apply(request.Document(), changes)
	return doc, nil, err
}

func projectRerank(_ oif.Request, result oif.Result, _ oif.View, route string) (oif.Document, error) {
	doc := result.Source()
	data, exists := doc.Root().Lookup("data")
	if !exists {
		return oif.Document{}, operations.Violation("/data", "The target result omitted native ranking data.")
	}
	if _, exists := doc.Root().Lookup("results"); exists {
		return oif.Document{}, operations.Violation("/results", "Native result collides with the projected result location.")
	}
	changes, err := operations.ModelChanges(doc, route)
	if err != nil {
		return oif.Document{}, err
	}
	changes = append(changes, remove("/data"), mappingChange("/results", data.Raw()))
	return oif.Apply(doc, changes)
}
