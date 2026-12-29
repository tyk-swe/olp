//go:build !wasip1

// Gateway-only document transformations. The WASI plugin ABI uses the base
// document parser and has no batch or Code Mode translation pipeline.

package oif

import "errors"

// WithDefaultByteLimit shares the parsed source while switching from a
// transport-specific byte cap to the default cap for subsequent transformations.
// The source must already fit the new limit. Depth and node limits are unchanged.
func (d Document) WithDefaultByteLimit() (Document, error) {
	if d.data == nil {
		return Document{}, &SourceError{Code: "missing_source"}
	}
	limit := (Limits{}).effective().MaxBytes
	if d.Len() > limit {
		return Document{}, &SourceError{Code: "byte_limit"}
	}
	if d.data.limits.MaxBytes == limit {
		return d, nil
	}
	next := *d.data
	next.limits.MaxBytes = limit
	return Document{data: &next}, nil
}

// Subdocument makes this value the root of a document. It shares immutable
// source text and rebases byte offsets and child indexes without parsing again.
func (v Value) Subdocument() (Document, error) {
	if v.data == nil {
		return Document{}, errors.New("missing source")
	}
	start, end := v.Bounds()
	src := v.data
	p := patcher{
		limits:   src.limits,
		nodes:    make([]node, 0, min(len(src.nodes), end-start)),
		members:  make([]member, 0, min(len(src.members), (end-start)/4)),
		elements: make([]int32, 0, min(len(src.elements), (end-start)/2)),
	}
	if _, err := p.copySubtree(src, v.index, -start, 0); err != nil {
		return Document{}, err
	}
	return Document{data: &document{raw: src.raw[start:end], nodes: p.nodes, members: p.members, elements: p.elements, limits: src.limits}}, nil
}
