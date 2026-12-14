package egress

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestValidateEndpointRefusesNonPublicAddresses(t *testing.T) {
	strict := Policy{Strict: true}
	listed := Policy{Strict: true, PlainHTTPHosts: []string{"127.0.0.1"}}
	for _, c := range []struct {
		policy   Policy
		endpoint string
	}{
		{strict, "https://127.0.0.1/v1"},
		{strict, "https://10.0.0.8/v1"},
		{strict, "https://172.16.4.4"},
		{strict, "https://192.168.1.1"},
		{strict, "https://169.254.169.254/latest/meta-data"},
		{strict, "https://100.64.0.1"},
		{strict, "https://0.0.0.0"},
		{strict, "https://[::1]/v1"},
		{strict, "https://[::ffff:10.0.0.1]/v1"},
		{strict, "https://[fd00::1]"},
		{strict, "https://[fe80::1]"},
		{strict, "https://[64:ff9b::7f00:1]"},
		{strict, "https://[2002:7f00:1::]"},
		{strict, "https://[2001::1]"},
		{strict, "https://[2001:db8::1]"},
		{listed, "http://127.0.0.1:8080/v1"},
	} {
		if _, err := (Policy{}).ValidateEndpoint(c.endpoint); err != nil {
			t.Errorf("default policy refused %s: %v", c.endpoint, err)
		}
		if _, err := c.policy.ValidateEndpoint(c.endpoint); !errors.Is(err, ErrUnsafeDestination) {
			t.Errorf("%s: got %v, want %v", c.endpoint, err, ErrUnsafeDestination)
		}
	}
}

func TestValidateEndpointRefusesMalformedEndpoints(t *testing.T) {
	for _, endpoint := range []string{
		"",
		" https://api.example.com",
		"api.example.com/v1",
		"//api.example.com/v1",
		"http://api.example.com/v1",
		"ftp://api.example.com/v1",
		"https://user:secret@api.example.com/v1",
		"https://api.example.com/v1#section",
		"https://api.example.com/v1/../admin",
		"https://api.example.com:99999/v1",
		"https://-api.example.com/v1",
	} {
		if got, err := (Policy{Strict: true}).ValidateEndpoint(endpoint); err == nil {
			t.Errorf("%q was accepted as %s", endpoint, got)
		}
	}
}

func TestValidateEndpointNormalizesAcceptedEndpoints(t *testing.T) {
	policy := Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")},
		PlainHTTPHosts:  []string{"Gateway.Internal"},
	}
	for _, c := range []struct{ endpoint, want string }{
		{"https://api_internal/v1?q=1", "https://api_internal/v1?q=1"},
		{"https://API.Example.com/v1/", "https://api.example.com/v1"},
		{"https://api.example.com:8443", "https://api.example.com:8443"},
		{"https://10.1.2.3/v1", "https://10.1.2.3/v1"},
		{"http://gateway.internal:8080/v1//", "http://gateway.internal:8080/v1"},
	} {
		got, err := policy.ValidateEndpoint(c.endpoint)
		if err != nil {
			t.Errorf("%s: %v", c.endpoint, err)
			continue
		}
		if got.String() != c.want {
			t.Errorf("%s: got %s, want %s", c.endpoint, got, c.want)
		}
	}
	if _, err := policy.ValidateEndpoint("https://10.2.0.1/v1"); !errors.Is(err, ErrUnsafeDestination) {
		t.Errorf("an address outside the exception was accepted: %v", err)
	}
}

func TestPermitsAppliesExceptionsToTheirOwnAddressFamily(t *testing.T) {
	policy := Policy{Strict: true, AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("fd12::/16")}}
	for address, want := range map[string]bool{
		"127.0.0.1":        true,
		"::ffff:127.0.0.1": true,
		"fd12::1":          true,
		"::1":              false,
		"fd13::1":          false,
		"10.0.0.1":         false,
		"4000::1":          false,
		"2606:4700::1111":  true,
		"8.8.8.8":          true,
	} {
		if got := policy.Permits(netip.MustParseAddr(address)); got != want {
			t.Errorf("Permits(%s) = %v, want %v", address, got, want)
		}
	}
}

func TestClientPinsDialsToPermittedAddressesAndChecksRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "reached")
	}))
	t.Cleanup(target.Close)
	redirecting := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	t.Cleanup(redirecting.Close)
	loopback := Policy{Strict: true, PlainHTTPHosts: []string{"127.0.0.1"}, AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}

	response, err := loopback.Client(time.Second).Get(redirecting.URL)
	if err != nil {
		t.Fatalf("a permitted destination was refused: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if string(body) != "reached" {
		t.Fatalf("permitted destination answered %q", body)
	}
	unlisted, err := (Policy{Strict: true}).Client(time.Second).Get(target.URL)
	if unlisted != nil {
		defer func() { _ = unlisted.Body.Close() }()
	}
	if !errors.Is(err, ErrUnsafeDestination) {
		t.Errorf("a loopback dial without an exception: got %v, want %v", err, ErrUnsafeDestination)
	}
	blocked := httptest.NewServer(http.RedirectHandler("https://10.0.0.1", http.StatusFound))
	defer blocked.Close()
	blockedResp, err := loopback.Client(time.Second).Get(blocked.URL)
	if blockedResp != nil {
		defer func() { _ = blockedResp.Body.Close() }()
	}
	if !errors.Is(err, ErrUnsafeDestination) {
		t.Errorf("redirect to blocked IP: %v", err)
	}
}

func TestConnectionClientCacheEvictsTheLeastRecentlyUsedClient(t *testing.T) {
	cache := NewConnectionClientCache(2)
	client := func(scope string) *http.Client {
		t.Helper()
		got, err := cache.ClientScoped(scope, Policy{}, nil, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	first, second := client("first"), client("second")
	if client("first") != first {
		t.Fatal("a cached client was not reused")
	}
	client("third")
	if client("first") != first {
		t.Error("the recently used client was evicted")
	}
	if client("second") == second {
		t.Error("the least recently used client outlived the capacity")
	}
}

func TestConnectionClientCacheDistinguishesConfigDimensions(t *testing.T) {
	cache := NewConnectionClientCache(8)
	t.Cleanup(cache.CloseIdleConnections)
	base, err := cache.ClientScoped("scope", Policy{}, nil, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	same, err := cache.ClientScoped("scope", Policy{}, nil, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if base != same {
		t.Fatal("identical inputs did not hit cache")
	}
	diffTimeout, err := cache.ClientScoped("scope", Policy{}, nil, nil, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	diffPolicy, err := cache.ClientScoped("scope", Policy{PlainHTTPHosts: []string{"example.internal"}}, nil, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	diffOpts, err := cache.ClientScoped("scope", Policy{}, &ConnectionOptions{MaxIdleConnsPerHost: new(32)}, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if diffTimeout == base || diffPolicy == base || diffOpts == base {
		t.Fatal("distinct connection dimensions collided on cache key")
	}
}

func TestValidateConnectionRefusesProxiesOnNonPublicAddresses(t *testing.T) {
	for proxy, want := range map[string]bool{
		"https://proxy.example.com:3128":  true,
		"socks5://proxy.example.com:1080": true,
		"socks5://127.0.0.1:1080":         false,
		"https://10.0.0.1:3128":           false,
		"http://proxy.example.com:3128":   false,
		"socks5h://proxy.example.com":     true,
		"https://proxy.example.com/path":  false,
	} {
		err := (Policy{Strict: true}).ValidateConnection(&ConnectionOptions{ProxyURL: proxy})
		if (err == nil) != want {
			t.Errorf("%s: accepted=%v, want %v (%v)", proxy, err == nil, want, err)
		}
	}
}

func TestProxyResolvesProviderHostname(t *testing.T) {
	targets := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targets <- r.Host
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	client, err := (Policy{}).ConnectionClient(&ConnectionOptions{ProxyURL: proxy.URL}, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	response, err := client.Get("https://local_ollama.invalid/v1")
	if response != nil {
		_ = response.Body.Close()
	}
	if err == nil {
		t.Fatal("accepted failed proxy negotiation")
	}
	select {
	case target := <-targets:
		if target != "local_ollama.invalid:443" {
			t.Errorf("unexpected CONNECT target %q", target)
		}
	default:
		t.Fatalf("provider hostname never reached the proxy: %v", err)
	}
}

func TestValidateConnectionSecretRefusesAmbiguousDocuments(t *testing.T) {
	if err := ValidateConnectionSecret([]byte(`{"proxy_username":"agent","proxy_password":"secret"}`)); err != nil {
		t.Fatalf("a proxy credential was refused: %v", err)
	}
	for _, secret := range []string{
		``,
		`[]`,
		`{}`,
		`{"proxy_username":"agent","proxy_username":"other"}`,
		`{"proxy_username":null}`,
		`{"proxy_username":"agent","token":"extra"}`,
		`{"proxy_username":"agent"} {"proxy_username":"other"}`,
		`{"proxy_password":"secret"}`,
		`{"proxy_username":"agent:other"}`,
		`{"proxy_username":"agent","proxy_password":"line\nbreak"}`,
		`{"proxy_username":"agent","client_certificate_pem":"-----BEGIN CERTIFICATE-----"}`,
	} {
		if err := ValidateConnectionSecret([]byte(secret)); err == nil {
			t.Errorf("%s was accepted", secret)
		}
	}
}

func TestRedactScrubsEveryEncodingOfACredential(t *testing.T) {
	var sensitive Sensitive
	sensitive.Add("sk-a", "  sk-a\"b<c\t", "")
	got := sensitive.Redact(`raw=sk-a"b<c escaped=sk-a\"b\u003cc lax=sk-a\"b<c short=sk-a`)
	if want := "raw=[REDACTED] escaped=[REDACTED] lax=[REDACTED] short=[REDACTED]"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if !sensitive.Contains("Bearer sk-a") || sensitive.Contains("Bearer sk-b") {
		t.Errorf("Contains did not track the recorded values")
	}
}

func TestApplyCredentialHeadersRequiresTheConfiguredNames(t *testing.T) {
	names := []string{"X-Api-Key", "x-organization"}
	header := http.Header{}
	if err := ApplyCredentialHeaders(header, names, []byte(`{"x-api-key":"key","X-Organization":"org"}`)); err != nil {
		t.Fatal(err)
	}
	if header.Get("X-Api-Key") != "key" || header.Get("X-Organization") != "org" {
		t.Fatalf("configured headers were not applied: %v", header)
	}
	for _, credential := range []string{
		`not json`,
		`{}`,
		`{"x-api-key":"key"}`,
		`{"x-api-key":"key","x-other":"org"}`,
		`{"x-api-key":"key","X-API-KEY":"again"}`,
		`{"x-api-key":"key","x-organization":null}`,
		`{"x-api-key":"key","x-organization":"org\r\nX-Injected: 1"}`,
	} {
		untouched := http.Header{}
		if err := ApplyCredentialHeaders(untouched, names, []byte(credential)); err == nil {
			t.Errorf("%s was accepted", credential)
		}
		if len(untouched) != 0 {
			t.Errorf("%s changed the request before failing: %v", credential, untouched)
		}
	}
}
