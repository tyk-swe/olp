package anthropic

import (
	"fmt"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/resources"
)

// Only protocol-defined content blocks own file sources. Tool inputs are
// application JSON and must never be traversed as Anthropic resource metadata.
func visitFileSourcesValue(params oif.Value, visit func(id string, fileIDVal oif.Value) error) error {
	var content func(oif.Value) error
	content = func(v oif.Value) error {
		if v.Kind() != oif.Array {
			return nil
		}
		for i := range v.Len() {
			block := v.Elem(i)
			if block.Kind() != oif.Object {
				continue
			}
			blockTypeVal, ok := block.Lookup("type")
			if !ok {
				continue
			}
			blockType, ok := blockTypeVal.Chars()
			if !ok {
				continue
			}
			switch blockType {
			case "container_upload":
				return fmt.Errorf("container-upload file references are unsupported in batch requests")
			case "image", "document":
				source, ok := block.Lookup("source")
				if !ok || source.Kind() != oif.Object {
					continue
				}
				srcTypeVal, ok := source.Lookup("type")
				if !ok {
					continue
				}
				srcType, ok := srcTypeVal.Chars()
				if !ok || srcType != "file" {
					continue
				}
				fileIDVal, hasID := source.Lookup("file_id")
				id, ok := fileIDVal.Chars()
				if !hasID || !ok || id == "" || source.Len() != 2 {
					return fmt.Errorf("invalid Anthropic file source")
				}
				if err := visit(id, fileIDVal); err != nil {
					return err
				}
			case "tool_result":
				if nested, ok := block.Lookup("content"); ok {
					if err := content(nested); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if system, ok := params.Lookup("system"); ok {
		if err := content(system); err != nil {
			return err
		}
	}
	if messages, ok := params.Lookup("messages"); ok && messages.Kind() == oif.Array {
		for i := range messages.Len() {
			msg := messages.Elem(i)
			if msg.Kind() != oif.Object {
				continue
			}
			if msgContent, ok := msg.Lookup("content"); ok {
				if err := content(msgContent); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func sameAffinity(resources []*resources.Resource) bool {
	if len(resources) < 2 {
		return true
	}
	first := resources[0]
	for _, file := range resources[1:] {
		if file.ProviderID != first.ProviderID || file.ProviderRevisionID != first.ProviderRevisionID || file.TargetID != first.TargetID || file.SlotID != first.SlotID ||
			!equalCredentialID(file.CredentialID, first.CredentialID) {
			return false
		}
	}
	return true
}

func equalCredentialID(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
