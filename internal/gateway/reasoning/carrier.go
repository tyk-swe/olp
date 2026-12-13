package reasoning

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const ChatContract = "chat-reasoning-v1"
const Header = "X-OLP-Reasoning-State"

type Digester interface {
	Digest(secrets.DigestPurpose, string) []byte
}

type Owner struct {
	Route, Key, EndUser, Account, Vendor string
	Serving                              oif.ServingIdentity
	Client, Upstream                     wire.Format
	Organization, Project                string
}

type Session struct {
	key     cipher.AEAD
	owner   Owner
	prefix  []byte
	native  oif.Document
	limit   int
	onDrop  func(string)
	dropped bool
	carried bool
}

func Prepare(d Digester, owner Owner, source, native oif.Document, headers http.Header, limit int, onDrop func(string)) (oif.Document, *Session, error) {
	client := owner.Client
	if client == wire.GeminiStream {
		client = wire.Gemini
	}
	if client == owner.Upstream || client.Operation() != "generation" {
		clean, changed, err := protocols.StripReplay(native, owner.Client)
		if !changed {
			return clean, nil, err
		}
		session := &Session{onDrop: onDrop}
		session.Drop("incompatible")
		return clean, session, err
	}
	foreign := protocols.HasForeignReasoning(source, client)
	if owner.Client == wire.Chat && headers.Get("X-OLP-Client-Contract") != ChatContract {
		if !foreign && !protocols.HasReplayEnvelope(source, owner.Client) {
			return native, nil, nil
		}
		session := &Session{onDrop: onDrop}
		session.Drop("incompatible")
		return native, session, nil
	}
	if d == nil || owner.Key == "" || owner.Route == "" || owner.Account == "" {
		if !foreign && !protocols.HasReplayEnvelope(source, owner.Client) {
			return native, nil, nil
		}
		session := &Session{onDrop: onDrop}
		session.Drop("unavailable")
		return native, session, nil
	}
	scope := owner
	scope.Client = client
	key, err := keyFor(d, scope, source)
	if err != nil {
		return native, nil, err
	}
	session := &Session{owner: scope, key: key, limit: limit, onDrop: onDrop}
	if foreign {
		session.Drop("incompatible")
	}
	if !protocols.HasReplayEnvelope(source, client) {
		session.native = native
		return native, session, nil
	}
	doc, prefix, err := protocols.RestoreReplay(source, client, native, owner.Upstream, session)
	if err != nil {
		return native, nil, err
	}
	session.prefix = prefix
	return doc, session, nil
}

func keyFor(d Digester, owner Owner, source oif.Document) (cipher.AEAD, error) {
	safety, _ := source.Lookup("/safety_identifier")
	user, _ := source.Lookup("/metadata/user_id")
	identity, err := json.Marshal(struct {
		Version      string
		Owner        Owner
		Safety, User string
	}{protocols.ReplayPrefix, owner, wire.StringValue(safety), wire.StringValue(user)})
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(d.Digest(secrets.CodeReasoningCarrierDigest, string(identity)))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Session) Replay() protocols.ReasoningReplay {
	if s == nil || s.key == nil {
		return nil
	}
	return s
}

func (s *Session) ChatHistory() vendors.ReasoningHistory {
	return vendors.ChatReasoning(s.owner.Vendor)
}

func (s *Session) Drop(reason string) {
	if !s.dropped && s.onDrop != nil {
		s.onDrop(reason)
	}
	s.dropped = true
}

func (s *Session) Private() bool { return s != nil && (s.dropped || s.carried) }

func (s *Session) Headers(headers http.Header) {
	if s != nil && s.dropped {
		headers.Set(Header, "dropped")
	}
}

func (s *Session) Seal(turn protocols.ReplayTurn) string {
	raw, err := json.Marshal(turn)
	if err != nil || len(raw) > protocols.MaxReplayBytes {
		s.Drop("oversize")
		return ""
	}
	if s.prefix == nil {
		prefix, err := protocols.ReplayFingerprint(s.native, s.owner.Upstream)
		if err != nil {
			s.Drop("unavailable")
			return ""
		}
		s.prefix = prefix
	}
	token := protocols.ReplayPrefix + base64.RawURLEncoding.EncodeToString(s.key.Seal(nil, nil, raw, s.prefix))
	if s.owner.Client == wire.Gemini {
		token = base64.StdEncoding.EncodeToString([]byte(token))
	}
	if s.limit > 0 && len(token)+turn.VisibleBytes+512 > s.limit {
		s.Drop("oversize")
		return ""
	}
	s.carried = true
	return token
}

func (s *Session) Open(token string, prefix []byte, echo [32]byte) (protocols.ReplayTurn, bool) {
	encoded, ok := strings.CutPrefix(token, protocols.ReplayPrefix)
	if !ok {
		s.Drop("invalid_version")
		return protocols.ReplayTurn{}, false
	}
	if len(encoded) > base64.RawURLEncoding.EncodedLen(protocols.MaxReplayBytes+s.key.Overhead()) || strings.ContainsAny(encoded, "\r\n") {
		s.Drop("invalid")
		return protocols.ReplayTurn{}, false
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		s.Drop("invalid")
		return protocols.ReplayTurn{}, false
	}
	plain, err := s.key.Open(nil, nil, data, prefix)
	var turn protocols.ReplayTurn
	if err != nil || json.Unmarshal(plain, &turn) != nil || len(turn.Items) == 0 || turn.Echo != echo {
		s.Drop("mismatch")
		return protocols.ReplayTurn{}, false
	}
	s.carried = true
	return turn, true
}
