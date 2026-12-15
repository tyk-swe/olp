package workload

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func issuerConfig() Config {
	return Config{
		Name:               "local",
		Issuer:             "https://issuer.test",
		JWKSURL:            "https://issuer.test/keys",
		Enabled:            true,
		Algorithms:         []string{"EdDSA"},
		Audiences:          []string{"service"},
		MaxLifetimeSeconds: 600,
		Mappings: []Mapping{{
			Name:         "specific",
			ProjectID:    "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
			Scopes:       []string{"tools"},
			Match:        map[string]string{"/org/name": "dev"},
			EndUserClaim: new("/org/user"),
		}},
	}
}

func signClaims(t *testing.T, key ed25519.PrivateKey, body string) string {
	t.Helper()
	encode := base64.RawURLEncoding.EncodeToString
	input := encode([]byte(`{"alg":"EdDSA","kid":"one"}`)) + "." + encode([]byte(body))
	return input + "." + encode(ed25519.Sign(key, []byte(input)))
}

func TestSignedWorkload(t *testing.T) {
	t.Parallel()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: pub, KeyID: "one", Use: "sig"}}})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKeys(data)
	if err != nil {
		t.Fatal(err)
	}
	config := issuerConfig()
	now := time.Unix(1000, 0)
	const body = `{"iss":"https://issuer.test","sub":"worker","aud":["other","service"],"iat":1000,"exp":1600,"nbf":1000,"org":{"name":"dev","user":"sam"}}`
	token, err := Parse(signClaims(t, key, body))
	if err != nil || token.Issuer() != config.Issuer || token.KeyID() != "one" || !token.Allowed(config, now) {
		t.Fatal(err)
	}
	identity, err := token.Verify(config, keys, now)
	if err != nil || identity.Subject != "worker" || identity.EndUser != "sam" ||
		identity.Mapping.Name != "specific" || identity.ExpiresAt.Unix() != 1600 {
		t.Fatal(identity, err)
	}
	for _, tc := range []struct {
		from, to string
		early    bool
	}{
		{"1600", "1601", true},
		{"1600", "1000", true},
		{`"nbf":1000`, `"nbf":1001`, true},
		{`"iat":1000`, `"iat":1001`, true},
		{"issuer.test", "else.test", true},
		{"worker", "", false},
		{"other", "service", false},
		{"service", "missing", false},
		{`["other","service"]`, "123", false},
		{"dev", "ops", false},
		{`"sam"`, "null", false},
	} {
		altered, err := Parse(signClaims(t, key, strings.Replace(body, tc.from, tc.to, 1)))
		if err != nil {
			t.Fatal(tc, err)
		}
		if _, err := altered.Verify(config, keys, now); !errors.Is(err, ErrToken) || tc.early && altered.Allowed(config, now) {
			t.Error(tc, err)
		}
	}
	fallback := config
	fallback.Mappings = []Mapping{config.Mappings[0], {Name: "fallback", ProjectID: config.Mappings[0].ProjectID, Scopes: []string{"tools"}}}
	if matched, err := token.Verify(fallback, keys, now); err != nil || matched.Mapping.Name != "specific" {
		t.Fatal("lost first match", err)
	}
	other, err := Parse(signClaims(t, key, strings.Replace(body, "dev", "ops", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if matched, err := other.Verify(fallback, keys, now); err != nil || matched.Mapping.Name != "fallback" || matched.EndUser != "" {
		t.Fatal("wrong fallback identity", err)
	}
	disabled, revoked, algorithm := config, config, config
	disabled.Enabled = false
	revoked.DisabledKeyIDs = []string{"one"}
	algorithm.Algorithms = []string{"RS256"}
	for _, c := range []Config{disabled, revoked, algorithm} {
		if _, err := token.Verify(c, keys, now); !errors.Is(err, ErrToken) || token.Allowed(c, now) {
			t.Error(c.Name, err)
		}
	}
	for _, set := range []map[string]jose.JSONWebKey{nil, {"one": {Key: pub, Algorithm: "RS256"}}, {"one": {Key: ed25519.NewKeyFromSeed(make([]byte, 32)).Public()}}} {
		if _, err := token.Verify(config, set, now); !errors.Is(err, ErrToken) {
			t.Fatal("accepted mismatched verification key")
		}
	}
	if _, err := token.Verify(config, keys, time.Unix(1600, 0)); !errors.Is(err, ErrToken) {
		t.Error("accepted at expiry")
	}
}

func TestMalformedTokenAndKeySets(t *testing.T) {
	t.Parallel()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"opaque",
		"!.!.!",
		strings.Repeat("a", MaxTokenBytes) + ".a.b",
		signClaims(t, key, `{"iss":"a","iat":1,"exp":"2"}`),
		signClaims(t, key, `{"iss":"a","iat":1,"exp":2,"nbf":1.5}`),
		signClaims(t, key, `{"iss":"a","iat":1,"exp":2,"exp":3}`),
	} {
		if _, err := Parse(raw); !errors.Is(err, ErrToken) {
			t.Error("accepted malformed bearer")
		}
	}
	good := jose.JSONWebKey{KeyID: "one", Key: pub}
	for _, keys := range [][]jose.JSONWebKey{
		{},
		{good, good},
		{{Key: pub}},
		{{KeyID: "private", Key: key}},
		{{KeyID: "enc", Key: pub, Use: "enc"}},
		{{KeyID: "bad", Key: pub, Algorithm: "HS256"}},
	} {
		data, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseKeys(data); !errors.Is(err, ErrKeys) {
			t.Fatal("accepted invalid key set")
		}
	}
}

func TestEntraAssertion(t *testing.T) {
	t.Parallel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	expired, err := Parse(signClaims(t, key, `{"iss":"issuer","aud":"service","scp":"read","iat":1,"exp":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := expired.EntraUser("issuer", "service"); !errors.Is(err, ErrToken) {
		t.Fatal("expired assertion accepted")
	}
	expiry := time.Now().Add(time.Hour).Unix()
	for _, tc := range []struct {
		extra string
		valid bool
	}{
		{`"scp":"read write","idtyp":"user"`, true},
		{`"scp":"read"`, true},
		{`"scp":"read","idtyp":"app"`, false},
		{`"scp":" "`, false},
		{`"roles":["read"]`, false},
		{`"scp":123`, false},
	} {
		raw := signClaims(t, key, fmt.Sprintf(`{"iss":"issuer","aud":"service","iat":1,"exp":%d,%s}`, expiry, tc.extra))
		token, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		assertion, err := token.EntraUser("issuer", "service")
		if (err == nil) != tc.valid {
			t.Error(tc, err)
		}
		if !tc.valid {
			continue
		}
		if assertion.Token() != raw || assertion.ExpiresAt().Unix() != expiry ||
			strings.Contains(fmt.Sprint(assertion), raw) || RequestAssertion(WithAssertion(t.Context(), raw)) != raw ||
			RequestAssertion(t.Context()) != "" {
			t.Fatal("assertion handling")
		}
		if _, err := token.EntraUser("other", "service"); !errors.Is(err, ErrToken) {
			t.Error("issuer mismatch")
		}
		if _, err := token.EntraUser("issuer", "other"); !errors.Is(err, ErrToken) {
			t.Error("audience mismatch")
		}
	}
}

func TestIssuerValidation(t *testing.T) {
	t.Parallel()
	c := issuerConfig()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for field, change := range map[string]func(*Config){
		"issuer":                     func(c *Config) { c.Issuer = "https://user@issuer.test" },
		"jwks_url":                   func(c *Config) { c.JWKSURL = "file:///keys" },
		"max_lifetime_seconds":       func(c *Config) { c.MaxLifetimeSeconds = 59 },
		"algorithms":                 func(c *Config) { c.Algorithms = []string{"none"} },
		"audiences":                  func(c *Config) { c.Audiences = []string{"a", "a"} },
		"disabled_key_ids":           func(c *Config) { c.DisabledKeyIDs = []string{"key\n"} },
		"mappings[1].name":           func(c *Config) { c.Mappings = append(c.Mappings, c.Mappings[0]) },
		"mappings[0].match":          func(c *Config) { c.Mappings[0].AgentPrincipal = true },
		"mappings[0].scopes":         func(c *Config) { c.Mappings[0].Scopes = []string{"admin"} },
		"mappings[0].route_groups":   func(c *Config) { c.Mappings[0].Scopes = []string{"inference"} },
		"mappings[0].allowed_agents": func(c *Config) { c.Mappings[0].AllowedAgents = []string{"bad"} },
	} {
		candidate := issuerConfig()
		change(&candidate)
		if p, ok := errors.AsType[*problem.Problem](candidate.Validate()); !ok || p.Field != field {
			t.Error(field, p)
		}
	}
}
