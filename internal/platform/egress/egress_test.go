package egress

import (
	"net/http"
	"net/http/httptest"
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
