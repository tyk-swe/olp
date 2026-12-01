package oif

import (
	"errors"
	"testing"
)

func TestParseJSONPreservesNestedValuesAtNodeLimit(t *testing.T) {
	t.Parallel()
	const source = ` {"output":[{"text":"a\u0062"},null,{"values":[0,1,2],"ok":true}],"finish":true} `
	const nodeCount = 12
	doc, err := ParseJSON([]byte(source), Limits{MaxNodes: nodeCount})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Raw() != source {
		t.Fatalf("source = %q, want %q", doc.Raw(), source)
	}
	for pointer, want := range map[string]string{
		"/output/0/text":     `"a\u0062"`,
		"/output/1":          "null",
		"/output/2/values":   "[0,1,2]",
		"/output/2/values/2": "2",
		"/output/2/ok":       "true",
		"/finish":            "true",
	} {
		value, ok := doc.Lookup(pointer)
		if !ok || value.Raw() != want {
			t.Errorf("lookup %q = %q, want %q", pointer, value.Raw(), want)
		}
	}
	_, limitErr := ParseJSONString(source, Limits{MaxNodes: nodeCount - 1})
	if problem, ok := errors.AsType[*SourceError](limitErr); !ok || problem.Code != "node_limit" {
		t.Fatalf("got %v, want node_limit", limitErr)
	}
}
