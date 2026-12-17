package interaction

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type assetChecker struct {
	document oif.Document
	resolved map[string]string
}

func (c assetChecker) requireResolved(path string) error {
	value, _ := c.document.Lookup(path)
	if id, ok := value.Text(); ok && id != "" && c.resolved[path] == id {
		return nil
	}
	return incompatible("resource_affinity", path, "asset_resource_authority", "Provider asset references require resolved ownership and historical serving authority.")
}

func (c assetChecker) requireIfPresent(parent oif.Value, field, path string) error {
	if _, present := parent.Lookup(field); !present {
		return nil
	}
	return c.requireResolved(path)
}

// checkAssetResources visits dialect-owned media positions only. A tool's own
// JSON may contain identically named keys without referring to provider state.
// Resource IDs require the existing authority's ownership and serving binding;
// retaining their spelling is not authorization to dereference them.
func checkAssetResources(document oif.Document, encodedWire wire.Format, resolved map[string]string) error {
	checker := assetChecker{document: document, resolved: resolved}
	root := document.Root()
	if encodedWire == wire.Responses {
		if err := checker.checkResponsesToolAssets(root); err != nil {
			return err
		}
	}
	for _, field := range [...]string{"messages", "input", "contents"} {
		for index, message := range member(root, field).Elements() {
			if err := checker.checkMessageAssets(field, index, message, encodedWire); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c assetChecker) checkResponsesToolAssets(root oif.Value) error {
	for i, tool := range member(root, "tools").Elements() {
		if valueText(member(tool, "type")) != "file_search" {
			continue
		}
		prefix := "/tools/" + strconv.Itoa(i) + "/vector_store_ids/"
		for j := range member(tool, "vector_store_ids").Elements() {
			if err := c.requireResolved(prefix + strconv.Itoa(j)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c assetChecker) checkMessageAssets(field string, index int, message oif.Value, encodedWire wire.Format) error {
	path := "/" + field + "/" + strconv.Itoa(index)
	partName := "content"
	if encodedWire == wire.Responses {
		var checkParts bool
		var err error
		partName, checkParts, err = c.checkResponsesItemAssets(message, path)
		if err != nil || !checkParts {
			return err
		}
	}
	if field == "contents" {
		partName = "parts"
	}
	return c.checkAssetParts(member(message, partName), path+"/"+partName, encodedWire)
}

func isResponsesAssetKind(kind string) bool {
	return kind == "input_file" || kind == "input_image" || kind == "computer_screenshot"
}

func isResponsesToolOutputKind(kind string) bool {
	return kind == "computer_call_output" || kind == "function_call_output" || kind == "custom_tool_call_output"
}

func (c assetChecker) checkResponsesItemAssets(message oif.Value, path string) (partName string, checkParts bool, err error) {
	kind := valueText(member(message, "type"))
	if isResponsesAssetKind(kind) {
		return "", false, c.requireIfPresent(message, "file_id", path+"/file_id")
	}
	if isResponsesToolOutputKind(kind) {
		output := member(message, "output")
		if output.Kind() == oif.Object && isResponsesAssetKind(valueText(member(output, "type"))) {
			if err := c.requireIfPresent(output, "file_id", path+"/output/file_id"); err != nil {
				return "", false, err
			}
		}
		return "output", true, nil
	}
	if kind != "" && kind != "message" {
		return "", false, nil
	}
	return "content", true, nil
}

func (c assetChecker) checkAssetParts(value oif.Value, path string, encodedWire wire.Format) error {
	for index, part := range value.Elements() {
		at := oif.Pointer(path, strconv.Itoa(index))
		if err := c.checkAssetPart(part, at, encodedWire); err != nil {
			return err
		}
	}
	return nil
}

func (c assetChecker) checkAssetPart(part oif.Value, at string, encodedWire wire.Format) error {
	switch encodedWire {
	case wire.Chat, wire.Responses:
		return c.checkOpenAIAssetPart(part, at)
	case wire.Anthropic:
		return c.checkAnthropicAssetPart(part, at, encodedWire)
	case wire.Gemini, wire.GeminiStream:
		return c.checkGeminiAssetPart(part, at)
	case wire.Bedrock:
		return c.checkBedrockAssetPart(part, at, encodedWire)
	default:
		return nil
	}
}

func (c assetChecker) checkOpenAIAssetPart(part oif.Value, at string) error {
	kind := valueText(member(part, "type"))
	if kind != "file" && !isResponsesAssetKind(kind) {
		return nil
	}
	if err := c.requireIfPresent(part, "file_id", at+"/file_id"); err != nil {
		return err
	}
	return c.requireIfPresent(member(part, "file"), "file_id", at+"/file/file_id")
}

func (c assetChecker) checkAnthropicAssetPart(part oif.Value, at string, encodedWire wire.Format) error {
	kind := valueText(member(part, "type"))
	if kind == "tool_result" {
		return c.checkAssetParts(member(part, "content"), at+"/content", encodedWire)
	}
	if kind != "image" && kind != "document" && kind != "container_upload" {
		return nil
	}
	if err := c.requireIfPresent(part, "file_id", at+"/file_id"); err != nil {
		return err
	}
	source := member(part, "source")
	if _, present := source.Lookup("file_id"); present || valueText(member(source, "type")) == "file" {
		return c.requireResolved(at + "/source/file_id")
	}
	return nil
}

func (c assetChecker) checkGeminiAssetPart(part oif.Value, at string) error {
	uri := valueText(member(member(part, "fileData"), "fileUri"))
	if uri == "" || !isProviderManagedGeminiURI(uri) {
		return nil
	}
	return c.requireResolved(at + "/fileData/fileUri")
}

func isProviderManagedGeminiURI(uri string) bool {
	parsed, err := url.Parse(uri)
	if err != nil {
		return true
	}
	return strings.HasPrefix(strings.TrimPrefix(uri, "/"), "files/") ||
		strings.EqualFold(strings.TrimSuffix(parsed.Hostname(), "."), "generativelanguage.googleapis.com") ||
		strings.EqualFold(parsed.Scheme, "gs") ||
		strings.EqualFold(parsed.Scheme, "s3")
}

func (c assetChecker) checkBedrockAssetPart(part oif.Value, at string, encodedWire wire.Format) error {
	for _, kind := range [...]string{"image", "document", "video"} {
		if err := c.requireIfPresent(member(member(part, kind), "source"), "s3Location", at+"/"+kind+"/source/s3Location"); err != nil {
			return err
		}
	}
	return c.checkAssetParts(member(member(part, "toolResult"), "content"), at+"/toolResult/content", encodedWire)
}
