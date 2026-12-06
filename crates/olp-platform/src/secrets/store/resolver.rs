use std::collections::BTreeMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use base64::Engine;
use base64::engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD};
use reqwest::Method;
use serde::Deserialize;
use serde::de::DeserializeOwned;
use url::Url;

use super::local::crc32c;
use super::reference::{
    Reference, StoreError, WrappedKey, azure_resource, is_clean, is_component, vault_resource,
};
use crate::secrets::file::read_raw_file;

const REQUEST_TIMEOUT: Duration = Duration::from_secs(15);
const MAX_SECRET_BYTES: usize = 64 << 10;
const MAX_RESPONSE_BYTES: usize = 256 << 10;
const MAX_VAULT_JWT_BYTES: usize = 32_768;

pub trait KeyUnwrapper: Send + Sync {
    fn unwrap<'a>(
        &'a self,
        key: &'a WrappedKey,
    ) -> Pin<Box<dyn Future<Output = Result<[u8; 32], StoreError>> + Send + 'a>>;
}

pub trait AwsKmsBackend: Send + Sync {
    fn decrypt_key<'a>(
        &'a self,
        region: &'a str,
        key_id: &'a str,
        ciphertext: &'a [u8],
        context: &'a BTreeMap<String, String>,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<u8>, StoreError>> + Send + 'a>>;

    fn get_secret_value<'a>(
        &'a self,
        region: &'a str,
        secret_id: &'a str,
        version: &'a str,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<u8>, StoreError>> + Send + 'a>>;
}

pub trait CloudCredentialsProvider: Send + Sync {
    fn google_token<'a>(
        &'a self,
    ) -> Pin<Box<dyn Future<Output = Result<String, StoreError>> + Send + 'a>>;

    fn azure_token<'a>(
        &'a self,
    ) -> Pin<Box<dyn Future<Output = Result<String, StoreError>> + Send + 'a>>;
}

pub struct Resolver {
    client: reqwest::Client,
    permits_plain_http: Arc<dyn Fn(&str) -> bool + Send + Sync>,
    getenv: Arc<dyn Fn(&str) -> String + Send + Sync>,
    aws: Option<Arc<dyn AwsKmsBackend>>,
    cloud_creds: Option<Arc<dyn CloudCredentialsProvider>>,
}

impl Resolver {
    pub fn new<P, G>(client: reqwest::Client, permits_plain_http: P, getenv: G) -> Self
    where
        P: Fn(&str) -> bool + Send + Sync + 'static,
        G: Fn(&str) -> String + Send + Sync + 'static,
    {
        Self {
            client,
            permits_plain_http: Arc::new(permits_plain_http),
            getenv: Arc::new(getenv),
            aws: None,
            cloud_creds: None,
        }
    }

    pub fn with_aws_backend(mut self, backend: Arc<dyn AwsKmsBackend>) -> Self {
        self.aws = Some(backend);
        self
    }

    pub fn with_cloud_credentials(mut self, creds: Arc<dyn CloudCredentialsProvider>) -> Self {
        self.cloud_creds = Some(creds);
        self
    }

    pub async fn resolve(&self, reference: &Reference) -> Result<Vec<u8>, StoreError> {
        reference.validate()?;
        let result = tokio::time::timeout(REQUEST_TIMEOUT, self.resolve_inner(reference))
            .await
            .map_err(|_| StoreError::Unavailable)??;
        if result.is_empty() || result.len() > MAX_SECRET_BYTES {
            return Err(StoreError::Unavailable);
        }
        Ok(result)
    }

    async fn resolve_inner(&self, reference: &Reference) -> Result<Vec<u8>, StoreError> {
        match reference.store.as_str() {
            "aws" => {
                let aws = self.aws.as_ref().ok_or(StoreError::Unavailable)?;
                aws.get_secret_value(&reference.region, &reference.secret_id, &reference.version)
                    .await
            }
            "gcp" => self.resolve_gcp(reference).await,
            "azure" => self.resolve_azure(reference).await,
            "vault" => self.resolve_vault(reference).await,
            _ => Err(StoreError::Unavailable),
        }
    }

    async fn resolve_gcp(&self, reference: &Reference) -> Result<Vec<u8>, StoreError> {
        #[derive(Deserialize)]
        struct GcpPayload {
            data: String,
            #[serde(rename = "dataCrc32c")]
            crc: String,
        }
        #[derive(Deserialize)]
        struct GcpOutput {
            name: String,
            payload: GcpPayload,
        }
        let creds = self.cloud_creds.as_ref().ok_or(StoreError::Unavailable)?;
        let token = creds.google_token().await?;
        let name = format!("{}/versions/{}", reference.secret_id, reference.version);
        let url = format!("https://secretmanager.googleapis.com/v1/{name}:access");
        let output: GcpOutput = self
            .json_request(
                Method::GET,
                &url,
                &[("Authorization", &format!("Bearer {token}"))],
                None,
            )
            .await?;
        if output.name != name {
            return Err(StoreError::Unavailable);
        }
        let secret = STANDARD
            .decode(output.payload.data)
            .map_err(|_| StoreError::Unavailable)?;
        let expected_crc = output
            .payload
            .crc
            .parse::<u32>()
            .map_err(|_| StoreError::Unavailable)?;
        if crc32c(&secret) != expected_crc {
            return Err(StoreError::Unavailable);
        }
        Ok(secret)
    }

    async fn resolve_azure(&self, reference: &Reference) -> Result<Vec<u8>, StoreError> {
        #[derive(Deserialize)]
        struct AzureOutput {
            value: String,
            id: String,
        }
        let mut parsed = azure_resource(&reference.secret_id, "secrets", false)?;
        let creds = self.cloud_creds.as_ref().ok_or(StoreError::Unavailable)?;
        let token = creds.azure_token().await?;
        parsed.set_path(&format!("{}/{}", parsed.path(), reference.version));
        parsed.set_query(Some("api-version=7.4"));
        let output: AzureOutput = self
            .json_request(
                Method::GET,
                parsed.as_str(),
                &[("Authorization", &format!("Bearer {token}"))],
                None,
            )
            .await?;
        if output.id != format!("{}/{}", reference.secret_id, reference.version) {
            return Err(StoreError::Unavailable);
        }
        Ok(output.value.into_bytes())
    }

    async fn resolve_vault(&self, reference: &Reference) -> Result<Vec<u8>, StoreError> {
        #[derive(Deserialize)]
        struct VaultMetadata {
            version: i64,
            destroyed: bool,
            deletion_time: String,
        }
        #[derive(Deserialize)]
        struct VaultInner {
            data: serde_json::Map<String, serde_json::Value>,
            metadata: VaultMetadata,
        }
        #[derive(Deserialize)]
        struct VaultOutput {
            data: VaultInner,
        }
        let mut parsed = vault_resource(&reference.secret_id)?;
        let token = self.vault_token(&parsed).await?;
        parsed.set_query(Some(&format!("version={}", reference.version)));
        let output: VaultOutput = self
            .json_request(
                Method::GET,
                parsed.as_str(),
                &[("X-Vault-Token", &token)],
                None,
            )
            .await?;
        if output.data.metadata.version.to_string() != reference.version
            || output.data.metadata.destroyed
            || !output.data.metadata.deletion_time.is_empty()
        {
            return Err(StoreError::Unavailable);
        }
        let Some(serde_json::Value::String(secret)) = output.data.data.get(&reference.field) else {
            return Err(StoreError::Unavailable);
        };
        Ok(secret.as_bytes().to_vec())
    }

    async fn unwrap_inner(&self, key: &WrappedKey) -> Result<Vec<u8>, StoreError> {
        match key.store.as_str() {
            "aws" => {
                let ciphertext = STANDARD
                    .decode(&key.ciphertext)
                    .map_err(|_| StoreError::Unavailable)?;
                if ciphertext.len() > 6144 {
                    return Err(StoreError::Unavailable);
                }
                let aws = self.aws.as_ref().ok_or(StoreError::Unavailable)?;
                aws.decrypt_key(&key.region, &key.key_id, &ciphertext, &key.context)
                    .await
            }
            "gcp" => self.unwrap_gcp(key).await,
            "azure" => self.unwrap_azure(key).await,
            "vault" => self.unwrap_vault(key).await,
            _ => Err(StoreError::Unavailable),
        }
    }

    async fn unwrap_gcp(&self, key: &WrappedKey) -> Result<Vec<u8>, StoreError> {
        #[derive(Deserialize)]
        struct GcpDecrypt {
            plaintext: String,
            #[serde(rename = "plaintextCrc32c")]
            crc: String,
        }
        let ciphertext = STANDARD
            .decode(&key.ciphertext)
            .map_err(|_| StoreError::Unavailable)?;
        let creds = self.cloud_creds.as_ref().ok_or(StoreError::Unavailable)?;
        let token = creds.google_token().await?;
        let url = format!("https://cloudkms.googleapis.com/v1/{}:decrypt", key.key_id);
        let body = serde_json::json!({
            "ciphertext": key.ciphertext,
            "ciphertextCrc32c": crc32c(&ciphertext).to_string(),
        });
        let output: GcpDecrypt = self
            .json_request(
                Method::POST,
                &url,
                &[("Authorization", &format!("Bearer {token}"))],
                Some(&body),
            )
            .await?;
        let plaintext = STANDARD
            .decode(output.plaintext)
            .map_err(|_| StoreError::Unavailable)?;
        let expected_crc = output
            .crc
            .parse::<u32>()
            .map_err(|_| StoreError::Unavailable)?;
        if crc32c(&plaintext) != expected_crc {
            return Err(StoreError::Unavailable);
        }
        Ok(plaintext)
    }

    async fn unwrap_azure(&self, key: &WrappedKey) -> Result<Vec<u8>, StoreError> {
        #[derive(Deserialize)]
        struct AzureDecrypt {
            value: String,
            kid: String,
        }
        let mut parsed = azure_resource(&key.key_id, "keys", true)?;
        let ciphertext = URL_SAFE_NO_PAD
            .decode(&key.ciphertext)
            .map_err(|_| StoreError::Unavailable)?;
        let creds = self.cloud_creds.as_ref().ok_or(StoreError::Unavailable)?;
        let token = creds.azure_token().await?;
        parsed.set_path(&format!("{}/decrypt", parsed.path()));
        parsed.set_query(Some("api-version=7.4"));
        let body = serde_json::json!({
            "alg": "RSA-OAEP-256",
            "value": URL_SAFE_NO_PAD.encode(ciphertext),
        });
        let output: AzureDecrypt = self
            .json_request(
                Method::POST,
                parsed.as_str(),
                &[("Authorization", &format!("Bearer {token}"))],
                Some(&body),
            )
            .await?;
        if output.kid != key.key_id {
            return Err(StoreError::Unavailable);
        }
        URL_SAFE_NO_PAD
            .decode(output.value)
            .map_err(|_| StoreError::Unavailable)
    }

    async fn unwrap_vault(&self, key: &WrappedKey) -> Result<Vec<u8>, StoreError> {
        #[derive(Deserialize)]
        struct VaultTransitData {
            plaintext: String,
        }
        #[derive(Deserialize)]
        struct VaultTransitOutput {
            data: VaultTransitData,
        }
        let mut parsed = vault_resource(&key.key_id)?;
        let mut parts: Vec<String> = parsed.path().split('/').map(str::to_owned).collect();
        if parts.len() < 5 || parts[parts.len() - 2] != "keys" {
            return Err(StoreError::Unavailable);
        }
        let token = self.vault_token(&parsed).await?;
        let idx = parts.len() - 2;
        "decrypt".clone_into(&mut parts[idx]);
        parsed.set_path(&parts.join("/"));
        let body = serde_json::json!({ "ciphertext": key.ciphertext });
        let output: VaultTransitOutput = self
            .json_request(
                Method::POST,
                parsed.as_str(),
                &[("X-Vault-Token", &token)],
                Some(&body),
            )
            .await?;
        STANDARD
            .decode(output.data.plaintext)
            .map_err(|_| StoreError::Unavailable)
    }

    async fn vault_token(&self, resource: &Url) -> Result<String, StoreError> {
        #[derive(Deserialize)]
        struct VaultAuth {
            client_token: String,
        }
        #[derive(Deserialize)]
        struct VaultLoginOutput {
            auth: VaultAuth,
        }
        let origin_raw = (self.getenv)("OLP_VAULT_ADDR");
        let origin = Url::parse(&origin_raw).map_err(|_| StoreError::Unavailable)?;
        let origin_host = origin.host_str().ok_or(StoreError::Unavailable)?;
        let res_host = resource.host_str().ok_or(StoreError::Unavailable)?;
        if (origin.scheme() != "https" && origin.scheme() != "http")
            || !origin.username().is_empty()
            || origin.password().is_some()
            || (!origin.path().is_empty() && origin.path() != "/")
            || origin.query().is_some()
            || origin.fragment().is_some()
            || resource.scheme() != origin.scheme()
            || !res_host.eq_ignore_ascii_case(origin_host)
            || resource.port_or_known_default() != origin.port_or_known_default()
        {
            return Err(StoreError::Unavailable);
        }
        if origin.scheme() == "http" && !(self.permits_plain_http)(origin_host) {
            return Err(StoreError::Unavailable);
        }
        let role = (self.getenv)("OLP_VAULT_ROLE");
        let mount_raw = (self.getenv)("OLP_VAULT_AUTH_MOUNT");
        let mount = if mount_raw.is_empty() {
            "jwt".to_owned()
        } else {
            mount_raw
        };
        if !is_clean(&role, 128) || !is_component(&mount) {
            return Err(StoreError::Unavailable);
        }
        let jwt_path = (self.getenv)("OLP_VAULT_JWT_FILE");
        let mut jwt_bytes = read_raw_file(jwt_path).map_err(|_| StoreError::Unavailable)?;
        if jwt_bytes.len() > MAX_VAULT_JWT_BYTES {
            jwt_bytes.fill(0);
            return Err(StoreError::Unavailable);
        }
        let jwt_text = std::str::from_utf8(&jwt_bytes)
            .map_err(|_| StoreError::Unavailable)?
            .trim()
            .to_owned();
        jwt_bytes.fill(0);
        if jwt_text.is_empty() || jwt_text.contains(['\0', '\r', '\n', '\t', ' ']) {
            return Err(StoreError::Unavailable);
        }
        let mut endpoint = resource.clone();
        endpoint.set_path(&format!("/v1/auth/{mount}/login"));
        endpoint.set_query(None);
        let body = serde_json::json!({ "role": role, "jwt": jwt_text });
        let output: VaultLoginOutput = self
            .json_request(Method::POST, endpoint.as_str(), &[], Some(&body))
            .await?;
        if !is_clean(&output.auth.client_token, 4096) {
            return Err(StoreError::Unavailable);
        }
        Ok(output.auth.client_token)
    }

    async fn json_request<T: DeserializeOwned>(
        &self,
        method: Method,
        endpoint: &str,
        headers: &[(&str, &str)],
        body: Option<&serde_json::Value>,
    ) -> Result<T, StoreError> {
        let mut req = self
            .client
            .request(method, endpoint)
            .header("Content-Type", "application/json");
        for &(name, value) in headers {
            req = req.header(name, value);
        }
        if let Some(payload) = body {
            req = req.json(payload);
        }
        let response = req.send().await.map_err(|_| StoreError::Unavailable)?;
        if !response.status().is_success() {
            return Err(StoreError::Unavailable);
        }
        let bytes = response
            .bytes()
            .await
            .map_err(|_| StoreError::Unavailable)?;
        if bytes.len() > MAX_RESPONSE_BYTES {
            return Err(StoreError::Unavailable);
        }
        serde_json::from_slice(&bytes).map_err(|_| StoreError::Unavailable)
    }
}

impl KeyUnwrapper for Resolver {
    fn unwrap<'a>(
        &'a self,
        key: &'a WrappedKey,
    ) -> Pin<Box<dyn Future<Output = Result<[u8; 32], StoreError>> + Send + 'a>> {
        Box::pin(async move {
            key.validate()?;
            let mut plaintext = tokio::time::timeout(REQUEST_TIMEOUT, self.unwrap_inner(key))
                .await
                .map_err(|_| StoreError::Unavailable)??;
            if plaintext.len() != 32 {
                plaintext.fill(0);
                return Err(StoreError::Unavailable);
            }
            let mut out = [0_u8; 32];
            out.copy_from_slice(&plaintext);
            plaintext.fill(0);
            Ok(out)
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    async fn spawn_mock_vault(secret_body: String, transit_plain_b64: String) -> String {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let listener = match tokio::net::TcpListener::bind("127.0.0.1:0").await {
            Ok(l) => l,
            Err(err) => panic!("bind failed: {err}"),
        };
        let addr = match listener.local_addr() {
            Ok(a) => a,
            Err(err) => panic!("local_addr failed: {err}"),
        };
        tokio::spawn(async move {
            loop {
                let Ok((mut stream, _)) = listener.accept().await else {
                    break;
                };
                let secret_body = secret_body.clone();
                let transit_plain_b64 = transit_plain_b64.clone();
                tokio::spawn(async move {
                    let mut buf = [0_u8; 4096];
                    let Ok(n) = stream.read(&mut buf).await else {
                        return;
                    };
                    let req = String::from_utf8_lossy(&buf[..n]);
                    let first_line = req.lines().next().unwrap_or("");
                    let body = if first_line.contains("/v1/auth/jwt/login") {
                        r#"{"auth":{"client_token":"s.client-token"}}"#.to_owned()
                    } else if first_line.contains("/v1/secret/data/provider") {
                        secret_body
                    } else if first_line.contains("/v1/transit/decrypt/master") {
                        format!(r#"{{"data":{{"plaintext":"{transit_plain_b64}"}}}}"#)
                    } else {
                        String::new()
                    };
                    let resp = format!(
                        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                        body.len(),
                        body
                    );
                    let _ = stream.write_all(resp.as_bytes()).await;
                });
            }
        });
        format!("http://{addr}")
    }

    #[tokio::test]
    async fn vault_resolver_pins_version_enforces_origin_and_unwraps_256bit_key() {
        use std::os::unix::fs::PermissionsExt;

        // ring is the workspace's chosen TLS crypto provider; aws-lc-rs is forbidden by check-rust.sh.
        #[allow(deprecated)]
        let _ = rustls::crypto::ring::default_provider().install_default();
        let dir = std::env::temp_dir().join(format!("olp-vault-test-{}", uuid::Uuid::new_v4()));
        assert!(std::fs::create_dir_all(&dir).is_ok());
        let jwt_path = dir.join("jwt");
        assert!(std::fs::write(&jwt_path, "workload.jwt.value\n").is_ok());
        assert!(
            std::fs::set_permissions(&jwt_path, std::fs::Permissions::from_mode(0o600)).is_ok()
        );

        let key_bytes = [0x4bu8; 32];
        let base_url = spawn_mock_vault(
            r#"{"data":{"data":{"api_key":"sk-pinned"},"metadata":{"version":3,"destroyed":false,"deletion_time":""}}}"#.to_owned(),
            STANDARD.encode(key_bytes),
        )
        .await;

        let origin = base_url.clone();
        let jwt_str = jwt_path.to_string_lossy().into_owned();
        let client = match reqwest::Client::builder().no_proxy().build() {
            Ok(c) => c,
            Err(err) => panic!("client build failed: {err}"),
        };
        let resolver = Resolver::new(
            client.clone(),
            |host| host == "127.0.0.1",
            move |name| match name {
                "OLP_VAULT_ADDR" => origin.clone(),
                "OLP_VAULT_ROLE" => "olp".to_owned(),
                "OLP_VAULT_JWT_FILE" => jwt_str.clone(),
                _ => String::new(),
            },
        );

        let reference = Reference {
            store: "vault".to_owned(),
            secret_id: format!("{base_url}/v1/secret/data/provider"),
            version: "3".to_owned(),
            region: String::new(),
            field: "api_key".to_owned(),
        };
        assert_eq!(
            resolver.resolve(&reference).await,
            Ok(b"sk-pinned".to_vec())
        );

        let wrong_version = Reference {
            version: "4".to_owned(),
            ..reference.clone()
        };
        assert_eq!(
            resolver.resolve(&wrong_version).await,
            Err(StoreError::Unavailable)
        );

        let wrapped = WrappedKey {
            store: "vault".to_owned(),
            key_id: format!("{base_url}/v1/transit/keys/master"),
            ciphertext: "vault:v1:sealed".to_owned(),
            region: String::new(),
            context: BTreeMap::new(),
        };
        assert_eq!(resolver.unwrap(&wrapped).await, Ok(key_bytes));

        let no_plain_http = Resolver::new(
            client,
            |_| false,
            move |name| match name {
                "OLP_VAULT_ADDR" => base_url.clone(),
                "OLP_VAULT_ROLE" => "olp".to_owned(),
                "OLP_VAULT_JWT_FILE" => jwt_path.to_string_lossy().into_owned(),
                _ => String::new(),
            },
        );
        assert_eq!(
            no_plain_http.resolve(&reference).await,
            Err(StoreError::Unavailable)
        );

        let _ = std::fs::remove_dir_all(&dir);
    }
}
