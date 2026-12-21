package connectors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tyk-swe/olp/plugin/abi"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const pluginHosting = "plugin"

var pluginDialects = []string{"openai-chat", "openai-responses", "anthropic-messages", "gemini-generate-content"}

func PluginDialects() []string { return slices.Clone(pluginDialects) }

type Plugin struct {
	Digest  string `json:"digest"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

type PluginProfile struct {
	profile  Profile
	hosting  hosting
	declared abi.Profile
	origins  []string
	patterns map[string]*regexp.Regexp
}

func NewPluginProfile(digest string, manifest abi.Manifest, id string) (*PluginProfile, error) {
	raw, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	return DecodePluginProfile(digest, raw, id)
}

func declaredProfile(plugin Plugin, manifest abi.Manifest, id string) (*PluginProfile, error) {
	plugin.Name, plugin.Version = manifest.Name, manifest.Version
	for _, declared := range manifest.Profiles {
		if declared.ID == id {
			return newPluginProfile(plugin, manifest.Origins, declared)
		}
	}
	return nil, fmt.Errorf("plugin %s declares no profile %q", manifest.Name, id)
}

func DecodePluginProfile(digest string, raw []byte, id string) (*PluginProfile, error) {
	if raw == nil {
		return nil, fmt.Errorf("plugin %s is not installed", digest)
	}
	var manifest abi.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, err
	}
	return declaredProfile(Plugin{Digest: digest}, manifest, id)
}

func ValidatePluginProfile(declared abi.Profile) error {
	_, err := newPluginProfile(Plugin{}, nil, declared)
	return err
}

type ProfileError struct {
	Field   string
	Message string
}

func (e *ProfileError) Error() string { return e.Field + ": " + e.Message }

func newPluginProfile(plugin Plugin, origins []string, declared abi.Profile) (*PluginProfile, error) {
	if slices.ContainsFunc(builtIns, func(p Profile) bool { return p.ID == declared.ID }) {
		return nil, &ProfileError{Field: "id", Message: fmt.Sprintf("Identify the profile with an ID of its own: %s is a built-in profile's.", declared.ID)}
	}
	base, ok := dialectProfile(declared.Dialect)
	if !ok {
		return nil, &ProfileError{Field: "dialect", Message: "Serve one of the dialects plugin profiles can serve: " + strings.Join(pluginDialects, ", ") + "."}
	}
	patterns, err := parseOptions(declared.Options)
	if err != nil {
		return nil, err
	}
	if err = parseGrant(declared.Grant); err != nil {
		return nil, err
	}
	placed, err := parseHosting(declared, base)
	if err != nil {
		return nil, err
	}
	authentication := AuthStaticCredential
	if declared.Grant != nil {
		authentication = AuthGrant
	}
	p := Profile{
		ID: declared.ID, Revision: plugin.Digest, Label: declared.Label, Kind: KindPlugin,
		Dialect: declared.Dialect, DialectRevision: base.DialectRevision, Hosting: pluginHosting,
		Authentication: []AuthMode{authentication}, Transport: "http", Operations: []string{"generation"},
		SemanticHeaders: slices.Clone(base.SemanticHeaders), QuerySettings: slices.Clone(base.QuerySettings),
		Plugin: &plugin, ModelDiscovery: declared.Hosting.Discovery != nil, OptionsSchema: optionsSchema(declared.Options),
		Strict: placed.envelope == nil && len(placed.rewrites) == 0 && !placed.forceStreaming,
	}
	return &PluginProfile{profile: withOperationMetadata(p), hosting: placed, declared: declared, origins: slices.Clone(origins), patterns: patterns}, nil
}

func dialectProfile(dialect string) (Profile, bool) {
	if !slices.Contains(pluginDialects, dialect) {
		return Profile{}, false
	}
	for _, p := range builtIns {
		if p.Dialect == dialect {
			return p, true
		}
	}
	return Profile{}, false
}

func (p *PluginProfile) Profile() Profile { return cloneProfile(p.profile) }

type pluginProfileJSON struct {
	Plugin  Plugin      `json:"plugin"`
	Origins []string    `json:"origins"`
	Profile abi.Profile `json:"profile"`
}

func (p *PluginProfile) MarshalJSON() ([]byte, error) {
	return json.Marshal(pluginProfileJSON{Plugin: *p.profile.Plugin, Origins: p.origins, Profile: p.declared})
}

func (p *PluginProfile) UnmarshalJSON(data []byte) error {
	var stored pluginProfileJSON
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	decoded, err := newPluginProfile(stored.Plugin, stored.Origins, stored.Profile)
	if err != nil {
		return err
	}
	*p = *decoded
	return nil
}

type template struct {
	text  string
	names []string
}

var placeholder = regexp.MustCompile(`\{([^{}]*)\}`)

func parseTemplate(text string, known func(name string) error) (template, error) {
	parsed := template{text: text}
	literal := placeholder.ReplaceAllStringFunc(text, func(match string) string {
		parsed.names = append(parsed.names, match[1:len(match)-1])
		return ""
	})
	if strings.ContainsAny(literal, "{}") {
		return template{}, errors.New("Use braces only around a placeholder.")
	}
	for _, name := range parsed.names {
		if err := known(name); err != nil {
			return template{}, err
		}
	}
	return parsed, nil
}

func (t template) uses(name string) bool { return slices.Contains(t.names, name) }

func (t template) render(values map[string]string) string {
	return placeholder.ReplaceAllStringFunc(t.text, func(match string) string { return values[match[1:len(match)-1]] })
}

type OptionError struct {
	Option  string
	Message string
}

func (e *OptionError) Error() string { return "option " + e.Option + ": " + e.Message }

func (p *PluginProfile) ValidateOptions(values map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if !slices.ContainsFunc(p.declared.Options, func(option abi.Option) bool { return option.Name == name }) {
			return &OptionError{Option: name, Message: "The profile declares no option with this name."}
		}
	}
	for _, option := range p.declared.Options {
		value, set := values[option.Name]
		switch {
		case !set && !option.Optional:
			return &OptionError{Option: option.Name, Message: "Set " + option.Label + "; the profile requires it."}
		case !set:
		case !validOptionValue(value):
			return &OptionError{Option: option.Name, Message: "Use 1–256 characters without control characters."}
		case len(option.Enum) > 0 && !slices.Contains(option.Enum, value):
			return &OptionError{Option: option.Name, Message: "Choose one of " + strings.Join(option.Enum, ", ") + "."}
		case option.Pattern != "" && !p.patterns[option.Name].MatchString(value):
			return &OptionError{Option: option.Name, Message: "Use a value matching " + option.Pattern + "."}
		case (value == "." || value == "..") && p.hosting.address.uses(optionPlaceholder+option.Name):
			return &OptionError{Option: option.Name, Message: "Use a value other than . or .., which would move the address."}
		}
	}
	return nil
}

func parseOptions(declared []abi.Option) (map[string]*regexp.Regexp, error) {
	if len(declared) > 16 {
		return nil, &ProfileError{Field: "options", Message: "Declare at most 16 options."}
	}
	patterns := map[string]*regexp.Regexp{}
	for i, option := range declared {
		field := fmt.Sprintf("options[%d]", i)
		switch {
		case !valueName.MatchString(option.Name):
			return nil, &ProfileError{Field: field + ".name", Message: "Name the option with 1–64 lowercase letters, digits and underscores, starting with a letter."}
		case slices.ContainsFunc(declared[:i], func(prior abi.Option) bool { return prior.Name == option.Name }):
			return nil, &ProfileError{Field: field + ".name", Message: "Declare each option once."}
		case !PlainText(option.Label, 1, 100):
			return nil, &ProfileError{Field: field + ".label", Message: "Label the option with 1–100 characters, without control characters."}
		case !PlainText(option.Description, 0, 500):
			return nil, &ProfileError{Field: field + ".description", Message: "Describe the option in at most 500 characters, without control characters."}
		case len(option.Enum) > 0 && option.Pattern != "":
			return nil, &ProfileError{Field: field + ".pattern", Message: "Declare an enum or a pattern, not both: the enum already fixes the values."}
		case len(option.Enum) > 64:
			return nil, &ProfileError{Field: field + ".enum", Message: "List at most 64 values."}
		}
		for j, value := range option.Enum {
			if !validOptionValue(value) || slices.Contains(option.Enum[:j], value) {
				return nil, &ProfileError{Field: fmt.Sprintf("%s.enum[%d]", field, j), Message: "List distinct values of 1–256 characters without control characters."}
			}
		}
		if option.Pattern == "" {
			continue
		}
		pattern, err := regexp.Compile(option.Pattern)
		if err != nil || len(option.Pattern) > 512 {
			return nil, &ProfileError{Field: field + ".pattern", Message: "Use a regular expression of at most 512 characters in RE2 syntax."}
		}
		patterns[option.Name] = pattern
	}
	return patterns, nil
}

func validOptionValue(value string) bool { return PlainText(value, 1, 256) }

func PlainText(text string, least, most int) bool {
	n := utf8.RuneCountInString(text)
	return utf8.ValidString(text) && n >= least && n <= most && !strings.ContainsFunc(text, unicode.IsControl)
}

func optionsSchema(declared []abi.Option) json.RawMessage {
	var properties bytes.Buffer
	required := []string{}
	properties.WriteByte('{')
	for i, option := range declared {
		schema := map[string]any{"type": "string", "title": option.Label, "minLength": 1, "maxLength": 256}
		if option.Description != "" {
			schema["description"] = option.Description
		}
		if len(option.Enum) > 0 {
			schema["enum"] = option.Enum
		}
		if option.Pattern != "" {
			schema["pattern"] = option.Pattern
		}
		if !option.Optional {
			required = append(required, option.Name)
		}
		value, _ := json.Marshal(schema)
		if i > 0 {
			properties.WriteByte(',')
		}
		writeMember(&properties, option.Name, value)
	}
	properties.WriteByte('}')
	schema, _ := json.Marshal(map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": json.RawMessage(properties.Bytes())})
	return schema
}

var listingPath = regexp.MustCompile(`^(/[A-Za-z0-9._~!$'()*+,;=:@-]+)+$`)

func validateDiscovery(declared abi.Hosting) error {
	discovery := declared.Discovery
	if discovery == nil {
		return nil
	}
	if len(discovery.Path) > 512 || !listingPath.MatchString(discovery.Path) || slices.ContainsFunc(strings.Split(discovery.Path, "/"), func(segment string) bool { return segment == "." || segment == ".." }) {
		return &ProfileError{Field: "hosting.discovery.path", Message: "Declare the listing's path under the address, such as /models: segments of letters, digits and URL punctuation, without dot segments, query or fragment."}
	}
	type listingField struct{ field, name string }
	fields := []listingField{{"hosting.discovery.models", discovery.Models}, {"hosting.discovery.id", discovery.ID}}
	if pagination := discovery.Pagination; pagination != nil {
		field := "hosting.discovery.pagination.parameter"
		_, placed := declared.Query[pagination.Parameter]
		switch {
		case !queryName.MatchString(pagination.Parameter):
			return &ProfileError{Field: field, Message: "Name the query parameter with 1–128 letters, digits, dots, underscores, tildes and hyphens."}
		case placed:
			return &ProfileError{Field: field, Message: "The hosting adaptation already places this query parameter."}
		}
		fields = append(fields, listingField{"hosting.discovery.pagination.cursor", pagination.Cursor})
		if pagination.More != "" {
			fields = append(fields, listingField{"hosting.discovery.pagination.more", pagination.More})
		}
	}
	for _, f := range fields {
		if !PlainText(f.name, 1, 128) {
			return &ProfileError{Field: f.field, Message: "Name a top-level field of the listing with 1–128 characters, without control characters."}
		}
	}
	return nil
}

func (p *PluginProfile) Discovery() (abi.Discovery, bool) {
	declared := p.declared.Hosting.Discovery
	if declared == nil {
		return abi.Discovery{}, false
	}
	discovery := *declared
	if declared.Pagination != nil {
		pagination := *declared.Pagination
		discovery.Pagination = &pagination
	}
	return discovery, true
}
