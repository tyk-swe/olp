package network

import "github.com/tyk-swe/olp/internal/domain/ptr"

type Options struct {
	ProxyURL                string `json:"proxy_url,omitempty"`
	TrustRootsPEM           string `json:"trust_roots_pem,omitempty"`
	CredentialID            string `json:"credential_id,omitempty"`
	ConnectTimeoutMS        *int64 `json:"connect_timeout_ms,omitempty"`
	TLSHandshakeTimeoutMS   *int64 `json:"tls_handshake_timeout_ms,omitempty"`
	ResponseHeaderTimeoutMS *int64 `json:"response_header_timeout_ms,omitempty"`
	IdleConnTimeoutMS       *int64 `json:"idle_conn_timeout_ms,omitempty"`
	MaxIdleConns            *int   `json:"max_idle_conns,omitempty"`
	MaxIdleConnsPerHost     *int   `json:"max_idle_conns_per_host,omitempty"`
	MaxConnsPerHost         *int   `json:"max_conns_per_host,omitempty"`
}

func (options *Options) Clone() *Options {
	if options == nil {
		return nil
	}
	return &Options{
		ProxyURL:                options.ProxyURL,
		TrustRootsPEM:           options.TrustRootsPEM,
		CredentialID:            options.CredentialID,
		ConnectTimeoutMS:        ptr.Clone(options.ConnectTimeoutMS),
		TLSHandshakeTimeoutMS:   ptr.Clone(options.TLSHandshakeTimeoutMS),
		ResponseHeaderTimeoutMS: ptr.Clone(options.ResponseHeaderTimeoutMS),
		IdleConnTimeoutMS:       ptr.Clone(options.IdleConnTimeoutMS),
		MaxIdleConns:            ptr.Clone(options.MaxIdleConns),
		MaxIdleConnsPerHost:     ptr.Clone(options.MaxIdleConnsPerHost),
		MaxConnsPerHost:         ptr.Clone(options.MaxConnsPerHost),
	}
}
