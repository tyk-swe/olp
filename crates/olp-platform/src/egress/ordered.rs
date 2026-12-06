use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::time::Duration;

use bytes::Bytes;
use http_body_util::{BodyExt, Full};
use hyper_util::rt::TokioIo;
use rustls::pki_types::ServerName;
use tokio::net::TcpStream;
use tokio_rustls::TlsConnector;
use url::Url;

use super::policy::{DnsLookup, EgressError, Policy, SystemDnsLookup};
use super::tls::{TlsProfile, build_rustls_config};
use crate::httpwire::{OrderedRequestStream, RequestHeaderOrder};

const DEFAULT_CONNECT_TIMEOUT: Duration = Duration::from_secs(5);

#[derive(Clone)]
pub struct OrderedHttp1Client {
    policy: Policy,
    tls_config: Arc<rustls::ClientConfig>,
    lookup: Arc<dyn DnsLookup>,
    header_order: Option<Arc<dyn RequestHeaderOrder>>,
    connect_timeout: Duration,
}

impl OrderedHttp1Client {
    pub fn new(
        policy: Policy,
        profile: TlsProfile,
        header_order: Option<Arc<dyn RequestHeaderOrder>>,
    ) -> Result<Self, EgressError> {
        let tls_config = build_rustls_config(profile, None, None)?;
        Ok(Self {
            policy,
            tls_config: Arc::new(tls_config),
            lookup: Arc::new(SystemDnsLookup),
            header_order,
            connect_timeout: DEFAULT_CONNECT_TIMEOUT,
        })
    }

    pub(crate) const fn from_parts(
        policy: Policy,
        tls_config: Arc<rustls::ClientConfig>,
        lookup: Arc<dyn DnsLookup>,
        header_order: Option<Arc<dyn RequestHeaderOrder>>,
        connect_timeout: Duration,
    ) -> Self {
        Self {
            policy,
            tls_config,
            lookup,
            header_order,
            connect_timeout,
        }
    }

    pub async fn send(
        &self,
        url: &Url,
        method: http::Method,
        headers: http::HeaderMap,
        body: Bytes,
    ) -> Result<http::Response<Bytes>, EgressError> {
        self.policy.validate_request_url(url)?;
        let host = url
            .host_str()
            .ok_or_else(|| EgressError::InvalidEndpoint("missing host".to_owned()))?;
        let port = url
            .port_or_known_default()
            .ok_or_else(|| EgressError::InvalidEndpoint("missing port".to_owned()))?;
        let ips = self.policy.resolve_with(host, self.lookup.as_ref()).await?;
        let tcp = connect_any(&ips, port, self.connect_timeout).await?;

        let path_and_query = match url.query() {
            Some(q) => format!("{}?{q}", url.path()),
            None => url.path().to_owned(),
        };
        let mut req_builder = http::Request::builder()
            .method(method)
            .uri(path_and_query)
            .header(http::header::HOST, host_header(url, host, port));
        for (name, value) in &headers {
            if name != http::header::HOST {
                req_builder = req_builder.header(name, value);
            }
        }
        let req = req_builder
            .body(Full::new(body))
            .map_err(|err| EgressError::Http(err.to_string()))?;

        if url.scheme() == "https" {
            let server_name = ServerName::try_from(host.to_owned())
                .map_err(|_| EgressError::TlsConfig("invalid TLS server name".to_owned()))?;
            let connector = TlsConnector::from(Arc::clone(&self.tls_config));
            let tls_stream = connector
                .connect(server_name, tcp)
                .await
                .map_err(|err| EgressError::TlsConfig(err.to_string()))?;
            self.dispatch_stream(tls_stream, req).await
        } else {
            self.dispatch_stream(tcp, req).await
        }
    }

    async fn dispatch_stream<S>(
        &self,
        stream: S,
        req: http::Request<Full<Bytes>>,
    ) -> Result<http::Response<Bytes>, EgressError>
    where
        S: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin + Send + 'static,
    {
        if let Some(ref order) = self.header_order {
            let ordered = OrderedRequestStream::new(stream, Arc::clone(order));
            send_http1_on_stream(ordered, req).await
        } else {
            send_http1_on_stream(stream, req).await
        }
    }
}

async fn send_http1_on_stream<S>(
    stream: S,
    req: http::Request<Full<Bytes>>,
) -> Result<http::Response<Bytes>, EgressError>
where
    S: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin + Send + 'static,
{
    let io = TokioIo::new(stream);
    let (mut sender, conn) = hyper::client::conn::http1::handshake(io)
        .await
        .map_err(|err| EgressError::Http(err.to_string()))?;
    tokio::spawn(async move {
        let _ = conn.await;
    });
    let resp = sender
        .send_request(req)
        .await
        .map_err(|err| EgressError::Http(err.to_string()))?;
    let (parts, incoming) = resp.into_parts();
    let collected = incoming
        .collect()
        .await
        .map_err(|err| EgressError::Http(err.to_string()))?
        .to_bytes();
    Ok(http::Response::from_parts(parts, collected))
}

async fn connect_any(
    ips: &[IpAddr],
    port: u16,
    timeout: Duration,
) -> Result<TcpStream, EgressError> {
    let mut last_err = String::from("no addresses");
    for &ip in ips {
        let addr = SocketAddr::new(ip, port);
        match tokio::time::timeout(timeout, TcpStream::connect(addr)).await {
            Ok(Ok(stream)) => return Ok(stream),
            Ok(Err(err)) => last_err = err.to_string(),
            Err(_) => "connect timeout".clone_into(&mut last_err),
        }
    }
    Err(EgressError::Http(last_err))
}

fn host_header(url: &Url, host: &str, port: u16) -> String {
    if let Some(explicit) = url.port() {
        format!("{host}:{explicit}")
    } else {
        let default_port = if url.scheme() == "https" { 443 } else { 80 };
        if port == default_port {
            host.to_owned()
        } else {
            format!("{host}:{port}")
        }
    }
}
