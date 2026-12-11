package network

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
