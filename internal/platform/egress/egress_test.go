package egress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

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

func stubTestDNS(t *testing.T, records map[string][]netip.Addr) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen test DNS: %v", err)
	}
	prev := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
		},
	}
	t.Cleanup(func() {
		net.DefaultResolver = prev
		_ = pc.Close()
	})
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if resp := buildDNSResponse(buf[:n], records); resp != nil {
				_, _ = pc.WriteTo(resp, addr)
			}
		}
	}()
}

func buildDNSResponse(req []byte, records map[string][]netip.Addr) []byte {
	if len(req) < 12 {
		return nil
	}
	pos := 12
	var labels []string
	for pos < len(req) {
		length := int(req[pos])
		pos++
		if length == 0 {
			break
		}
		if pos+length > len(req) {
			return nil
		}
		labels = append(labels, strings.ToLower(string(req[pos:pos+length])))
		pos += length
	}
	if pos+4 > len(req) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(req[pos : pos+2])
	qend := pos + 4
	name := strings.Join(labels, ".")
	var answers []netip.Addr
	for _, ip := range records[name] {
		ip = ip.Unmap()
		if (qtype == 1 && ip.Is4()) || (qtype == 28 && ip.Is6()) {
			answers = append(answers, ip)
		}
	}
	resp := make([]byte, 0, 12+(qend-12)+len(answers)*28)
	resp = append(resp, req[0], req[1], 0x81, 0x80)
	resp = binary.BigEndian.AppendUint16(resp, 1)
	resp = binary.BigEndian.AppendUint16(resp, uint16(len(answers)))
	resp = append(resp, 0, 0, 0, 0)
	resp = append(resp, req[12:qend]...)
	for _, ip := range answers {
		resp = append(resp, 0xc0, 0x0c)
		if ip.Is4() {
			resp = binary.BigEndian.AppendUint16(resp, 1)
		} else {
			resp = binary.BigEndian.AppendUint16(resp, 28)
		}
		resp = binary.BigEndian.AppendUint16(resp, 1)
		resp = binary.BigEndian.AppendUint32(resp, 60)
		raw := ip.AsSlice()
		resp = binary.BigEndian.AppendUint16(resp, uint16(len(raw)))
		resp = append(resp, raw...)
	}
	return resp
}

type socks5Target struct {
	atyp byte
	host string
	port uint16
}

func startTestSOCKS5Proxy(t *testing.T) (string, <-chan socks5Target) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5 proxy: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	targets := make(chan socks5Target, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				var hdr [2]byte
				if _, err := io.ReadFull(c, hdr[:]); err != nil || hdr[0] != 5 {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				if _, err := c.Write([]byte{5, 0}); err != nil {
					return
				}
				var req [4]byte
				if _, err := io.ReadFull(c, req[:]); err != nil || req[0] != 5 || req[1] != 1 {
					return
				}
				var host string
				switch req[3] {
				case 1:
					var raw [4]byte
					if _, err := io.ReadFull(c, raw[:]); err != nil {
						return
					}
					host = netip.AddrFrom4(raw).String()
				case 4:
					var raw [16]byte
					if _, err := io.ReadFull(c, raw[:]); err != nil {
						return
					}
					host = netip.AddrFrom16(raw).String()
				case 3:
					var size [1]byte
					if _, err := io.ReadFull(c, size[:]); err != nil {
						return
					}
					domain := make([]byte, size[0])
					if _, err := io.ReadFull(c, domain); err != nil {
						return
					}
					host = string(domain)
				default:
					return
				}
				var portBuf [2]byte
				if _, err := io.ReadFull(c, portBuf[:]); err != nil {
					return
				}
				targets <- socks5Target{atyp: req[3], host: host, port: binary.BigEndian.Uint16(portBuf[:])}
				_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
			}(conn)
		}
	}()
	return ln.Addr().String(), targets
}

func TestStrictHTTPAndHTTPSProxyPinResolvedIPs(t *testing.T) {
	const (
		ipv4Target = "93.184.216.34"
		ipv6Target = "2606:2800:220:1:248:1893:25c8:1946"
	)
	stubTestDNS(t, map[string][]netip.Addr{
		"rebind.example.test": {netip.MustParseAddr(ipv4Target)},
		"ipv6.example.test":   {netip.MustParseAddr(ipv6Target)},
	})

	httpTargets := make(chan string, 16)
	httpProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpTargets <- r.Host
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer httpProxy.Close()

	httpsTargets := make(chan string, 16)
	httpsProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpsTargets <- r.Host
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer httpsProxy.Close()

	policy := Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	cache := NewConnectionClientCache(8)
	defer cache.CloseIdleConnections()

	httpOpts := &ConnectionOptions{ProxyURL: httpProxy.URL}
	httpsOpts := &ConnectionOptions{ProxyURL: httpsProxy.URL, TrustRootsPEM: serverTrustRootsPEM(t, httpsProxy)}

	clients := []struct {
		name      string
		build     func(*ConnectionOptions) (*http.Client, error)
		opts      *ConnectionOptions
		targets   <-chan string
		targetURL string
		wantHost  string
	}{
		{
			name:      "ConnectionClient/http/ipv4",
			build:     func(o *ConnectionOptions) (*http.Client, error) { return policy.ConnectionClient(o, nil, time.Second) },
			opts:      httpOpts,
			targets:   httpTargets,
			targetURL: "https://rebind.example.test/v1",
			wantHost:  ipv4Target + ":443",
		},
		{
			name: "RawConnectionClient/http/ipv4",
			build: func(o *ConnectionOptions) (*http.Client, error) {
				return policy.RawConnectionClient(o, nil, time.Second)
			},
			opts:      httpOpts,
			targets:   httpTargets,
			targetURL: "https://rebind.example.test/v1",
			wantHost:  ipv4Target + ":443",
		},
		{
			name: "PublicDestinationClient/http/ipv4",
			build: func(o *ConnectionOptions) (*http.Client, error) {
				return policy.PublicDestinationClient(o, nil, time.Second)
			},
			opts:      httpOpts,
			targets:   httpTargets,
			targetURL: "https://rebind.example.test/v1",
			wantHost:  ipv4Target + ":443",
		},
		{
			name:      "EphemeralClient/http/ipv4",
			build:     func(o *ConnectionOptions) (*http.Client, error) { return policy.EphemeralClient(o, nil, time.Second) },
			opts:      httpOpts,
			targets:   httpTargets,
			targetURL: "https://rebind.example.test/v1",
			wantHost:  ipv4Target + ":443",
		},
		{
			name: "ConnectionClientCache/http/ipv4",
			build: func(o *ConnectionOptions) (*http.Client, error) {
				return cache.ClientScoped("scope-http-v4", policy, o, nil, time.Second)
			},
			opts:      httpOpts,
			targets:   httpTargets,
			targetURL: "https://rebind.example.test/v1",
			wantHost:  ipv4Target + ":443",
		},
		{
			name:      "ConnectionClient/https/ipv4",
			build:     func(o *ConnectionOptions) (*http.Client, error) { return policy.ConnectionClient(o, nil, time.Second) },
			opts:      httpsOpts,
			targets:   httpsTargets,
			targetURL: "https://rebind.example.test/v1",
			wantHost:  ipv4Target + ":443",
		},
		{
			name: "PublicDestinationClient/https/ipv4",
			build: func(o *ConnectionOptions) (*http.Client, error) {
				return policy.PublicDestinationClient(o, nil, time.Second)
			},
			opts:      httpsOpts,
			targets:   httpsTargets,
			targetURL: "https://rebind.example.test/v1",
			wantHost:  ipv4Target + ":443",
		},
		{
			name:      "ConnectionClient/http/ipv6",
			build:     func(o *ConnectionOptions) (*http.Client, error) { return policy.ConnectionClient(o, nil, time.Second) },
			opts:      httpOpts,
			targets:   httpTargets,
			targetURL: "https://ipv6.example.test/v1",
			wantHost:  "[" + ipv6Target + "]:443",
		},
		{
			name:      "ConnectionClient/https/ipv6",
			build:     func(o *ConnectionOptions) (*http.Client, error) { return policy.ConnectionClient(o, nil, time.Second) },
			opts:      httpsOpts,
			targets:   httpsTargets,
			targetURL: "https://ipv6.example.test/v1",
			wantHost:  "[" + ipv6Target + "]:443",
		},
	}

	for _, tc := range clients {
		t.Run(tc.name, func(t *testing.T) {
			client, err := tc.build(tc.opts)
			if err != nil {
				t.Fatalf("build client: %v", err)
			}
			defer client.CloseIdleConnections()
			resp, err := client.Get(tc.targetURL)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if err == nil {
				t.Fatal("expected failed proxy negotiation")
			}
			select {
			case got := <-tc.targets:
				if got != tc.wantHost {
					t.Fatalf("CONNECT target = %q, want %q", got, tc.wantHost)
				}
			case <-time.After(time.Second):
				t.Fatalf("timed out waiting for CONNECT target; client err=%v", err)
			}
		})
	}
}

func TestStrictSOCKS5PinsResolvedIPsAndRejectsSOCKS5h(t *testing.T) {
	const (
		ipv4Target = "93.184.216.34"
		ipv6Target = "2606:2800:220:1:248:1893:25c8:1946"
	)
	stubTestDNS(t, map[string][]netip.Addr{
		"rebind.example.test": {netip.MustParseAddr(ipv4Target)},
		"ipv6.example.test":   {netip.MustParseAddr(ipv6Target)},
	})
	socksAddr, targets := startTestSOCKS5Proxy(t)

	strict := Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}

	t.Run("strict socks5 pins ipv4 and ipv6 literals", func(t *testing.T) {
		client, err := strict.PublicDestinationClient(&ConnectionOptions{ProxyURL: "socks5://" + socksAddr}, nil, time.Second)
		if err != nil {
			t.Fatalf("PublicDestinationClient: %v", err)
		}
		defer client.CloseIdleConnections()

		for _, tc := range []struct {
			url      string
			wantATYP byte
			wantHost string
		}{
			{"https://rebind.example.test/v1", 1, ipv4Target},
			{"https://ipv6.example.test/v1", 4, ipv6Target},
		} {
			resp, err := client.Get(tc.url)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if err == nil {
				t.Fatalf("expected SOCKS5 refusal for %s", tc.url)
			}
			select {
			case got := <-targets:
				if got.atyp != tc.wantATYP || got.host != tc.wantHost || got.port != 443 {
					t.Fatalf("SOCKS5 target = %+v, want atyp=%d host=%q port=443", got, tc.wantATYP, tc.wantHost)
				}
			case <-time.After(time.Second):
				t.Fatalf("timed out waiting for SOCKS5 target; err=%v", err)
			}
		}
	})

	t.Run("strict rejects socks5h everywhere without leaking credentials", func(t *testing.T) {
		const secretToken = "super-secret-proxy-pass"
		opts := &ConnectionOptions{ProxyURL: "socks5h://" + socksAddr}
		optsWithCreds := &ConnectionOptions{ProxyURL: "socks5h://user:" + secretToken + "@" + socksAddr}
		secretJSON := []byte(`{"proxy_username":"alice","proxy_password":"` + secretToken + `"}`)

		assertRejected := func(label string, err error) {
			t.Helper()
			if err == nil {
				t.Fatalf("%s: expected error for socks5h under Strict=true", label)
			}
			msg := err.Error()
			if !strings.Contains(msg, "socks5h") || !strings.Contains(msg, "socks5://") {
				t.Fatalf("%s: error %q should explain socks5h is unsupported and direct to socks5://", label, msg)
			}
			if strings.Contains(msg, secretToken) {
				t.Fatalf("%s: error leaked secret: %q", label, msg)
			}
		}

		assertRejected("ValidateConnection", strict.ValidateConnection(opts))
		assertRejected("ValidateConnection(embedded creds)", strict.ValidateConnection(optsWithCreds))
		_, err := strict.ConnectionClient(opts, secretJSON, time.Second)
		assertRejected("ConnectionClient", err)
		_, err = strict.RawConnectionClient(opts, secretJSON, time.Second)
		assertRejected("RawConnectionClient", err)
		_, err = strict.PublicDestinationClient(opts, secretJSON, time.Second)
		assertRejected("PublicDestinationClient", err)
		_, err = strict.EphemeralClient(opts, secretJSON, time.Second)
		assertRejected("EphemeralClient", err)
		cache := NewConnectionClientCache(4)
		defer cache.CloseIdleConnections()
		_, err = cache.ClientScoped("scope-socks5h", strict, opts, secretJSON, time.Second)
		assertRejected("ConnectionClientCache.ClientScoped", err)

		// Asymmetric policy: non-strict proxy policy with strict destination policy.
		_, err = (Policy{}).prepareConnection(opts, nil, time.Second, Policy{Strict: true})
		assertRejected("prepareConnection(target.Strict=true)", err)
	})

	t.Run("non-strict socks5h forwards hostname", func(t *testing.T) {
		client, err := (Policy{}).ConnectionClient(&ConnectionOptions{ProxyURL: "socks5h://" + socksAddr}, nil, time.Second)
		if err != nil {
			t.Fatalf("non-strict ConnectionClient(socks5h): %v", err)
		}
		defer client.CloseIdleConnections()
		resp, err := client.Get("https://local_ollama.invalid/v1")
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Fatal("expected SOCKS5 refusal")
		}
		select {
		case got := <-targets:
			if got.atyp != 3 || got.host != "local_ollama.invalid" || got.port != 443 {
				t.Fatalf("non-strict socks5h target = %+v, want atyp=3 host=local_ollama.invalid port=443", got)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for non-strict socks5h target; err=%v", err)
		}
	})
}

func TestStrictProxyPinnedIPPreservesTLSSNIAndHostHeader(t *testing.T) {
	const targetHostname = "provider.example.test"
	stubTestDNS(t, map[string][]netip.Addr{
		targetHostname: {netip.MustParseAddr("127.0.0.1")},
	})

	// Generate a self-signed certificate with a hostname SAN (no IP SAN).
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: targetHostname},
		DNSNames:     []string{targetHostname},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	leafCert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	rootsPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))

	var gotSNI, gotHost string
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		gotHost = r.Host
		_, _ = io.WriteString(w, "ok")
	}))
	backend.TLS = &tls.Config{Certificates: []tls.Certificate{leafCert}}
	backend.StartTLS()
	defer backend.Close()
	_, backendPort, err := net.SplitHostPort(backend.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split backend addr: %v", err)
	}

	connectTargets := make(chan string, 4)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		connectTargets <- r.Host
		upstream, err := net.DialTimeout("tcp", r.Host, time.Second)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() {
			defer func() { _ = upstream.Close(); _ = clientConn.Close() }()
			_, _ = io.Copy(upstream, clientConn)
		}()
		go func() {
			defer func() { _ = upstream.Close(); _ = clientConn.Close() }()
			_, _ = io.Copy(clientConn, upstream)
		}()
	}))
	defer proxy.Close()

	policy := Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	client, err := policy.ConnectionClient(&ConnectionOptions{
		ProxyURL:      proxy.URL,
		TrustRootsPEM: rootsPEM,
	}, nil, 2*time.Second)
	if err != nil {
		t.Fatalf("ConnectionClient: %v", err)
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get(fmt.Sprintf("https://%s:%s/v1/models", targetHostname, backendPort))
	if err != nil {
		t.Fatalf("GET through strict HTTP proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("unexpected response status=%d body=%q", resp.StatusCode, string(body))
	}
	wantConnect := net.JoinHostPort("127.0.0.1", backendPort)
	if gotConnect := <-connectTargets; gotConnect != wantConnect {
		t.Fatalf("CONNECT target = %q, want %q", gotConnect, wantConnect)
	}
	if gotSNI != targetHostname {
		t.Fatalf("TLS SNI = %q, want %q", gotSNI, targetHostname)
	}
	wantHostHeader := net.JoinHostPort(targetHostname, backendPort)
	if gotHost != wantHostHeader {
		t.Fatalf("HTTP Host header = %q, want %q", gotHost, wantHostHeader)
	}
}

func TestStrictTunnelDefenseInDepthRejectsNonIPAndSOCKS5h(t *testing.T) {
	httpProxyURL, _ := url.Parse("http://127.0.0.1:8080")
	socks5hURL, _ := url.Parse("socks5h://127.0.0.1:1080")
	strict := Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	dialer := &net.Dialer{Timeout: time.Second}

	dHTTP := connectionDialer{policy: strict, targetPolicy: strict, proxy: httpProxyURL}
	if _, err := dHTTP.tunnel(context.Background(), dialer, "rebind.example.test:443"); err == nil {
		t.Fatal("expected tunnel to reject non-IP target in strict mode")
	}

	dSOCKS5h := connectionDialer{policy: strict, targetPolicy: strict, proxy: socks5hURL}
	if _, err := dSOCKS5h.tunnel(context.Background(), dialer, "93.184.216.34:443"); !errors.Is(err, errStrictSocks5hUnsupported) {
		t.Fatalf("expected errStrictSocks5hUnsupported, got %v", err)
	}
}
