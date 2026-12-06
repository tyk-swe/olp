use std::collections::BTreeMap;
use std::future::Future;
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::Arc;

use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{DateTime, Utc};
use http::{HeaderMap, Method};
use olp_domain::problem::Problem;
use olp_platform::egress::Policy;
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing};
use sqlx::types::Json;
use sqlx::{PgExecutor, PgPool, Postgres, Transaction};
use subtle::ConstantTimeEq;
use uuid::Uuid;

use crate::authz::{MachinePrincipalInit, Operation, Principal, ProjectAccess, User};
use crate::error::AccessError;
use crate::http_guard::{ClientIpResolver, management_bearer};
use crate::reply::{CSRF_HEADER, RECENT_COOKIE, SESSION_COOKIE, cookie_value};

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

pub type RecentConsumer = Arc<
    dyn for<'a> Fn(
            &'a mut Transaction<'_, Postgres>,
            &'a [u8],
            &'a str,
            &'a str,
            &'a str,
        ) -> BoxFuture<'a, Result<(), AccessError>>
        + Send
        + Sync,
>;

#[derive(Clone)]
pub struct AccessConfig {
    pub pool: PgPool,
    pub installation: String,
    pub origin: String,
    pub auth: Arc<AuthKey>,
    pub keys: Arc<KeyRing>,
    pub egress: Option<Arc<Policy>>,
    pub client_ip: Option<ClientIpResolver>,
    pub consume_recent: Option<RecentConsumer>,
    pub limits_enforced: bool,
    pub local_login_disabled: bool,
}

#[derive(Clone)]
pub struct AccessServer {
    pool: PgPool,
    installation: String,
    origin: String,
    auth: Arc<AuthKey>,
    keys: Arc<KeyRing>,
    egress: Option<Arc<Policy>>,
    client_ip: Option<ClientIpResolver>,
    consume_recent: Option<RecentConsumer>,
    limits_enforced: bool,
    local_login_disabled: bool,
}

impl AccessServer {
    pub fn new(cfg: AccessConfig) -> Self {
        Self {
            pool: cfg.pool,
            installation: cfg.installation,
            origin: cfg.origin.trim_end_matches('/').to_owned(),
            auth: cfg.auth,
            keys: cfg.keys,
            egress: cfg.egress,
            client_ip: cfg.client_ip,
            consume_recent: cfg.consume_recent,
            limits_enforced: cfg.limits_enforced,
            local_login_disabled: cfg.local_login_disabled,
        }
    }

    pub const fn pool(&self) -> &PgPool {
        &self.pool
    }

    pub fn installation(&self) -> &str {
        &self.installation
    }

    pub fn origin(&self) -> &str {
        &self.origin
    }

    pub fn auth_key(&self) -> &AuthKey {
        &self.auth
    }

    pub fn key_ring(&self) -> &KeyRing {
        &self.keys
    }

    pub fn egress(&self) -> Option<&Policy> {
        self.egress.as_deref()
    }

    pub const fn limits_enforced(&self) -> bool {
        self.limits_enforced
    }

    pub const fn local_login_disabled(&self) -> bool {
        self.local_login_disabled
    }

    pub fn resolve_client_ip(&self, headers: &HeaderMap, peer: Option<SocketAddr>) -> String {
        if let Some(resolver) = &self.client_ip {
            return resolver(headers, peer);
        }
        peer.map(|addr| addr.ip().to_string()).unwrap_or_default()
    }

    pub fn csrf_token(&self, session_token: &str) -> String {
        URL_SAFE_NO_PAD.encode(self.auth.digest(DigestPurpose::Csrf, session_token))
    }

    pub async fn consume_recent(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        headers: &HeaderMap,
        principal: &Principal,
        purpose: &str,
        resource: &str,
    ) -> Result<(), AccessError> {
        let Some(consumer) = &self.consume_recent else {
            return Err(AccessError::Unexpected("recent_auth_unconfigured"));
        };
        let digest = self.auth.digest(
            DigestPurpose::RecentAuth,
            &cookie_value(headers, RECENT_COOKIE),
        );
        consumer(tx, &digest, &principal.session_id, purpose, resource).await
    }

    pub async fn authenticate_pool(
        &self,
        method: &Method,
        headers: &HeaderMap,
    ) -> Result<Principal, AccessError> {
        self.authenticate_with(&self.pool, method, headers).await
    }

    pub async fn authenticate_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        method: &Method,
        headers: &HeaderMap,
    ) -> Result<Principal, AccessError> {
        self.authenticate_with(&mut **tx, method, headers).await
    }

    pub async fn authenticate_with<'e, E>(
        &self,
        executor: E,
        method: &Method,
        headers: &HeaderMap,
    ) -> Result<Principal, AccessError>
    where
        E: PgExecutor<'e>,
    {
        if let Some(secret) = management_bearer(headers) {
            return self.machine_principal(executor, secret).await;
        }
        self.session_principal(executor, method, headers).await
    }

    async fn session_principal<'e, E>(
        &self,
        executor: E,
        method: &Method,
        headers: &HeaderMap,
    ) -> Result<Principal, AccessError>
    where
        E: PgExecutor<'e>,
    {
        let token = cookie_value(headers, SESSION_COOKIE);
        let digest = self.auth.digest(DigestPurpose::Session, &token);
        let row: Option<SessionPrincipalRow> = sqlx::query_as(SESSION_PRINCIPAL_SQL)
            .bind(digest.as_slice())
            .fetch_optional(executor)
            .await?;
        let Some(row) = row else {
            return Err(authentication_required().into());
        };
        if *method != Method::GET && *method != Method::HEAD {
            let expected = self.csrf_token(&token);
            let provided = headers
                .get(CSRF_HEADER)
                .and_then(|v| v.to_str().ok())
                .unwrap_or_default();
            if !bool::from(provided.as_bytes().ct_eq(expected.as_bytes())) {
                return Err(Problem::fail(
                    403,
                    "csrf_invalid",
                    "Reload the console before trying again.",
                )
                .into());
            }
        }
        let all_projects = row.5 == "global";
        let user = User {
            id: row.0,
            email: row.1,
            display_name: row.2,
            role: row.3,
            active: row.4,
            access_scope: row.5,
            etag: row.6,
            created_at: row.7,
            updated_at: row.8,
        };
        Ok(Principal::from_user(
            user,
            row.9,
            token,
            all_projects,
            row.10.0,
            row.11.0,
        ))
    }

    async fn machine_principal<'e, E>(
        &self,
        executor: E,
        secret: &str,
    ) -> Result<Principal, AccessError>
    where
        E: PgExecutor<'e>,
    {
        let mut parts = secret.split('_');
        let (Some(_prefix), Some(lookup_id), Some(_body), None) =
            (parts.next(), parts.next(), parts.next(), parts.next())
        else {
            return Err(authentication_required().into());
        };
        let row: Option<MachinePrincipalRow> = sqlx::query_as(MACHINE_PRINCIPAL_SQL)
            .bind(lookup_id)
            .fetch_optional(executor)
            .await?;
        let Some(row) = row else {
            return Err(authentication_required().into());
        };
        if !row.5
            || !self
                .auth
                .verify(DigestPurpose::ManagementToken, secret, &row.3)
        {
            return Err(authentication_required().into());
        }
        let scopes: Vec<Operation> = row
            .2
            .0
            .iter()
            .filter_map(|name| Operation::parse(name))
            .collect();
        let all_projects_flag = row.6;
        let creator_role = row.8;
        let creator_global = row.9 == "global";
        let effective_all = all_projects_flag && creator_global;
        let organizations = if all_projects_flag {
            row.11.0
        } else {
            BTreeMap::new()
        };
        let projects = if effective_all {
            BTreeMap::new()
        } else {
            resolve_machine_projects(all_projects_flag, creator_global, &row.7.0, &row.10.0)
        };
        let principal = Principal::from_machine(MachinePrincipalInit {
            id: row.0,
            display_name: row.1,
            creator: row.4,
            all_projects: effective_all,
            projects,
            organizations,
            scopes,
            creator_role,
        });
        Ok(principal)
    }

    pub async fn require_project<'e, E>(
        &self,
        executor: E,
        principal: &Principal,
        project_id: Option<&str>,
    ) -> Result<(), AccessError>
    where
        E: PgExecutor<'e>,
    {
        let Some(project_id) = project_id else {
            if principal.all_projects {
                return Ok(());
            }
            return Err(Problem::forbidden().into());
        };
        principal.require_project(Some(project_id), ProjectAccess::View)?;
        let uuid = Uuid::parse_str(project_id).map_err(|_| Problem::not_found())?;
        let exists: bool =
            sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.projects WHERE id = $1)")
                .bind(uuid)
                .fetch_one(executor)
                .await?;
        if !exists {
            return Err(Problem::not_found().into());
        }
        principal.require_project(Some(project_id), ProjectAccess::Change)?;
        Ok(())
    }

    pub(crate) async fn begin_installation_lock(
        &self,
    ) -> Result<Transaction<'_, Postgres>, AccessError> {
        let mut tx = self.pool.begin().await?;
        sqlx::query("SELECT id FROM olp.installation WHERE singleton FOR UPDATE")
            .execute(&mut *tx)
            .await?;
        Ok(tx)
    }
}

type SessionPrincipalRow = (
    String,
    String,
    String,
    String,
    bool,
    String,
    String,
    DateTime<Utc>,
    DateTime<Utc>,
    String,
    Json<BTreeMap<String, String>>,
    Json<BTreeMap<String, String>>,
);

type MachinePrincipalRow = (
    String,
    String,
    Json<Vec<String>>,
    Vec<u8>,
    String,
    bool,
    bool,
    Json<Vec<String>>,
    String,
    String,
    Json<BTreeMap<String, String>>,
    Json<BTreeMap<String, String>>,
);

const SESSION_PRINCIPAL_SQL: &str = "\
SELECT u.id::text, u.email, u.display_name, u.role, u.active, u.access_scope, \
       u.etag::text, u.created_at, u.updated_at, s.id::text, \
       COALESCE((SELECT jsonb_object_agg(m.project_id, m.role) \
                 FROM olp.effective_project_members m WHERE m.user_id = u.id), '{}'::jsonb), \
       COALESCE((SELECT jsonb_object_agg(o.organization_id, o.role) \
                 FROM olp.organization_members o WHERE o.user_id = u.id), '{}'::jsonb) \
FROM olp.sessions s \
JOIN olp.users u ON u.id = s.user_id \
WHERE s.digest = $1 AND s.expires_at > now() AND u.active AND u.oidc_authorized \
  AND (s.auth_method <> 'local' OR s.mfa_verified \
       OR (NOT EXISTS (SELECT 1 FROM olp.mfa_factors f WHERE f.user_id = u.id) \
           AND NOT COALESCE((SELECT value <> 'false' FROM olp.settings WHERE key = 'auth.mfa_required'), false)))";

const MACHINE_PRINCIPAL_SQL: &str = "\
SELECT t.id::text, t.name, t.scopes, t.digest, t.created_by::text, \
       t.expires_at > now() AND t.revoked_at IS NULL AND u.active AND u.oidc_authorized, \
       t.all_projects, t.project_ids, u.role, u.access_scope, \
       COALESCE((SELECT jsonb_object_agg(m.project_id, m.role) \
                 FROM olp.effective_project_members m WHERE m.user_id = u.id), '{}'::jsonb), \
       CASE WHEN t.all_projects \
            THEN COALESCE((SELECT jsonb_object_agg(o.organization_id, o.role) \
                           FROM olp.organization_members o WHERE o.user_id = u.id), '{}'::jsonb) \
            ELSE '{}'::jsonb END \
FROM olp.management_tokens t \
JOIN olp.users u ON u.id = t.created_by \
WHERE t.lookup_id = $1";

fn resolve_machine_projects(
    all_projects: bool,
    creator_global: bool,
    token_project_ids: &[String],
    creator_memberships: &BTreeMap<String, String>,
) -> BTreeMap<String, String> {
    let mut projects = BTreeMap::new();
    let candidate_ids: Vec<&str> = if all_projects {
        creator_memberships.keys().map(String::as_str).collect()
    } else {
        token_project_ids.iter().map(String::as_str).collect()
    };
    for id in candidate_ids {
        if creator_global {
            projects.insert(id.to_owned(), "manager".to_owned());
        } else if let Some(role) = creator_memberships.get(id) {
            projects.insert(id.to_owned(), role.clone());
        }
    }
    projects
}

fn authentication_required() -> Problem {
    Problem::fail(401, "authentication_required", "Sign in to continue.")
}
