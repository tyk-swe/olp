package sessions

import (
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/platform/coordination"
)

//go:embed scripts/session_create.lua
var sessionCreateSource string

//go:embed scripts/session_touch.lua
var sessionTouchSource string

//go:embed scripts/session_initialize.lua
var sessionInitializeSource string

//go:embed scripts/session_delete.lua
var sessionDeleteSource string

//go:embed scripts/session_certify.lua
var sessionCertifySource string

type sessionScript struct{ source, digest string }

func newSessionScript(source string) sessionScript {
	sum := sha1.Sum([]byte(source))
	return sessionScript{source: source, digest: hex.EncodeToString(sum[:])}
}

var (
	sessionCreateScript     = newSessionScript(sessionCreateSource)
	sessionTouchScript      = newSessionScript(sessionTouchSource)
	sessionInitializeScript = newSessionScript(sessionInitializeSource)
	sessionDeleteScript     = newSessionScript(sessionDeleteSource)
	sessionCertifyScript    = newSessionScript(sessionCertifySource)
)

var errMalformedSessionState = errors.New("mcp: malformed session state in the shared store")

type Commander interface {
	Do(ctx context.Context, args ...string) (any, error)
}

type Store struct {
	client    Commander
	namespace string
}

func New(client Commander, namespace string) (*Store, error) {
	if concrete, ok := client.(*coordination.Client); client == nil || (ok && concrete == nil) {
		return nil, errors.New("mcp: a Valkey client is required")
	}
	if len(namespace) < 1 || len(namespace) > 128 {
		return nil, errors.New("mcp: session namespace must be 1-128 characters")
	}
	for index := 0; index < len(namespace); index++ {
		c := namespace[index]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z',
			c == ':', c == '_', c == '-':
		default:
			return nil, errors.New("mcp: session namespace may only contain ASCII letters, digits, ':', '_' and '-'")
		}
	}
	return &Store{client: client, namespace: namespace}, nil
}

func (s *Store) sessionKey(binding Binding, id string) string {
	return s.namespace + ":{" + binding.principal.capacityScope() + "}:session:" + binding.member(id)
}

func (s *Store) indexKey(binding Binding) string {
	return s.namespace + ":{" + binding.principal.capacityScope() + "}:sessions"
}

func (s *Store) eval(ctx context.Context, script sessionScript, keys []string, args ...string) (any, error) {
	command := make([]string, 0, 3+len(keys)+len(args))
	command = append(command, "EVALSHA", script.digest, strconv.Itoa(len(keys)))
	command = append(command, keys...)
	command = append(command, args...)
	value, err := s.client.Do(ctx, command...)
	if noSessionScript(err) {
		command[0], command[1] = "EVAL", script.source
		value, err = s.client.Do(ctx, command...)
	}
	return value, err
}

func noSessionScript(err error) bool {
	command, ok := errors.AsType[*coordination.CommandError](err)
	if !ok || command.Ambiguous || command.Cause == nil {
		return false
	}
	return strings.Contains(command.Cause.Error(), "NOSCRIPT")
}

func encodeServerCapabilities(cap ServerCapabilities) string {
	var b strings.Builder
	if cap.Resources {
		b.WriteByte('r')
	}
	if cap.Prompts {
		b.WriteByte('p')
	}
	return b.String()
}

func decodeServerCapabilities(raw string) (ServerCapabilities, bool) {
	if raw == "" {
		return ServerCapabilities{}, false
	}
	var cap ServerCapabilities
	for i := range len(raw) {
		switch raw[i] {
		case 'r':
			cap.Resources = true
		case 'p':
			cap.Prompts = true
		default:
			return ServerCapabilities{}, false
		}
	}
	return cap, true
}

func (s *Store) Create(ctx context.Context, record Record) (bool, error) {
	toolsets := record.PinnedToolsets()
	toolsetID := record.ToolsetID
	toolsetRevisionID := record.ToolsetRevisionID
	if len(toolsets) > 0 && toolsetID == "" {
		toolsetID = toolsets[0].ID
		toolsetRevisionID = toolsets[0].RevisionID
	}
	args := []string{
		record.Binding.member(record.ID),
		strconv.FormatInt(IdleTimeout.Milliseconds(), 10),
		strconv.Itoa(MaxPerKey),
		record.Binding.installationID, record.Binding.projectID, record.Binding.scope(),
		record.Protocol, toolsetID, toolsetRevisionID, record.ReleaseID,
	}
	for _, serverID := range slices.Sorted(maps.Keys(record.Certifications)) {
		args = append(args, serverID, string(record.Certifications[serverID]))
	}
	if len(toolsets) > 1 {
		encoded, err := json.Marshal(toolsets)
		if err != nil {
			return false, err
		}
		args = append(args, "toolsets", string(encoded))
	}
	for _, serverID := range slices.Sorted(maps.Keys(record.Capabilities)) {
		if encoded := encodeServerCapabilities(record.Capabilities[serverID]); encoded != "" {
			args = append(args, "cap:"+serverID, encoded)
		}
	}
	value, err := s.eval(ctx, sessionCreateScript,
		[]string{s.sessionKey(record.Binding, record.ID), s.indexKey(record.Binding)}, args...)
	if err != nil {
		return false, err
	}
	created, ok := sessionReplyInt(value)
	if !ok || created < 0 || created > 1 {
		return false, errMalformedSessionState
	}
	return created == 1, nil
}

func (s *Store) Access(ctx context.Context, id string, binding Binding) (Record, bool, error) {
	value, err := s.eval(ctx, sessionTouchScript,
		[]string{s.sessionKey(binding, id), s.indexKey(binding)},
		binding.member(id), strconv.FormatInt(IdleTimeout.Milliseconds(), 10))
	if err != nil {
		return Record{}, false, err
	}
	fields, found, err := sessionReplyFields(value)
	if err != nil || !found {
		return Record{}, false, err
	}
	record, err := sessionRecordFromFields(id, binding, fields)
	if err != nil {
		return Record{}, false, err
	}
	if record.Binding != binding {
		return Record{}, false, nil
	}
	return record, true, nil
}

func (s *Store) Initialize(ctx context.Context, id string, binding Binding) (bool, error) {
	value, err := s.eval(ctx, sessionInitializeScript, []string{s.sessionKey(binding, id)})
	if err != nil {
		return false, err
	}
	marked, ok := sessionReplyInt(value)
	if !ok || marked < 0 || marked > 1 {
		return false, errMalformedSessionState
	}
	return marked == 1, nil
}

func (s *Store) Certify(ctx context.Context, id string, binding Binding, serverID string, state Certification) (bool, error) {
	value, err := s.eval(ctx, sessionCertifyScript, []string{s.sessionKey(binding, id)}, serverID, string(state))
	if err != nil {
		return false, err
	}
	updated, ok := sessionReplyInt(value)
	if !ok || updated < 0 || updated > 1 {
		return false, errMalformedSessionState
	}
	return updated == 1, nil
}

func (s *Store) Delete(ctx context.Context, id string, binding Binding) (bool, error) {
	value, err := s.eval(ctx, sessionDeleteScript,
		[]string{s.sessionKey(binding, id), s.indexKey(binding)}, binding.member(id))
	if err != nil {
		return false, err
	}
	removed, ok := sessionReplyInt(value)
	if !ok || removed < 0 || removed > 1 {
		return false, errMalformedSessionState
	}
	return removed == 1, nil
}

func sessionReplyInt(value any) (int64, bool) {
	switch reply := value.(type) {
	case int64:
		return reply, true
	case int:
		return int64(reply), true
	default:
		return 0, false
	}
}

func sessionReplyFields(value any) (map[string]string, bool, error) {
	if value == nil {
		return nil, false, nil
	}
	flat, ok := value.([]any)
	if !ok {
		return nil, false, errMalformedSessionState
	}
	if len(flat) == 0 {
		return nil, false, nil
	}
	if len(flat)%2 != 0 {
		return nil, false, errMalformedSessionState
	}
	fields := make(map[string]string, len(flat)/2)
	for index := 0; index < len(flat); index += 2 {
		name, nameOK := flat[index].(string)
		field, fieldOK := flat[index+1].(string)
		if !nameOK || !fieldOK {
			return nil, false, errMalformedSessionState
		}
		fields[name] = field
	}
	return fields, true, nil
}

func sessionRecordFromFields(id string, binding Binding, fields map[string]string) (Record, error) {
	initialized := fields["initialized"]
	if (initialized != "0" && initialized != "1") ||
		fields["installation_id"] == "" || fields["project_id"] == "" ||
		fields["principal_digest"] == "" || fields["protocol"] == "" ||
		fields["toolset_id"] == "" || fields["toolset_revision_id"] == "" || fields["release_id"] == "" {
		return Record{}, errMalformedSessionState
	}
	certifications := map[string]Certification{}
	capabilities := map[string]ServerCapabilities{}
	for name, value := range fields {
		if serverID, found := strings.CutPrefix(name, "cert:"); found {
			state := Certification(value)
			if serverID == "" || (state != Certified && state != Drifted && state != Invalid) {
				return Record{}, errMalformedSessionState
			}
			certifications[serverID] = state
			continue
		}
		if serverID, found := strings.CutPrefix(name, "cap:"); found {
			capVal, valid := decodeServerCapabilities(value)
			if serverID == "" || !valid {
				return Record{}, errMalformedSessionState
			}
			capabilities[serverID] = capVal
		}
	}
	var toolsets []PinnedToolset
	if rawToolsets := fields["toolsets"]; rawToolsets != "" {
		if err := json.Unmarshal([]byte(rawToolsets), &toolsets); err != nil || len(toolsets) == 0 {
			return Record{}, errMalformedSessionState
		}
		for _, ts := range toolsets {
			if ts.ID == "" || ts.RevisionID == "" {
				return Record{}, errMalformedSessionState
			}
		}
	}
	stored := Binding{
		installationID: fields["installation_id"],
		projectID:      fields["project_id"],
		principal:      binding.principal,
	}
	if fields["principal_digest"] != binding.scope() {
		stored.principal = principalIdentity{}
	}
	return Record{
		ID: id, Binding: stored, Protocol: fields["protocol"],
		ToolsetID: fields["toolset_id"], ToolsetRevisionID: fields["toolset_revision_id"],
		Toolsets: toolsets, ReleaseID: fields["release_id"],
		Certifications: certifications, Capabilities: capabilities,
		Initialized: initialized == "1",
	}, nil
}
