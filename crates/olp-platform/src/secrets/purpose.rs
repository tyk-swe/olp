use std::fmt;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum DigestPurpose {
    SamlState,
    SamlCookie,
    SamlAssertion,
    MfaChallenge,
    MfaRecovery,
    Workload,
    WorkloadAgent,
    CacheKey,
    ApiKey,
    EndUser,
    ManagementToken,
    Session,
    RecentAuth,
    DelegationConsent,
    Csrf,
    OidcState,
    OidcCookie,
    Invitation,
    Admission,
    Mutation,
    Installation,
    BatchSubmission,
    RetainedSubmission,
    RetainedListCursor,
    Approval,
    AgentPrincipal,
    DelegationToken,
    DelegationPair,
    TaskCapability,
    BatchLine,
    ToolInput,
    ToolCall,
    McpEnrollment,
}

impl DigestPurpose {
    pub const ALL: [Self; 33] = [
        Self::SamlState,
        Self::SamlCookie,
        Self::SamlAssertion,
        Self::MfaChallenge,
        Self::MfaRecovery,
        Self::Workload,
        Self::WorkloadAgent,
        Self::CacheKey,
        Self::ApiKey,
        Self::EndUser,
        Self::ManagementToken,
        Self::Session,
        Self::RecentAuth,
        Self::DelegationConsent,
        Self::Csrf,
        Self::OidcState,
        Self::OidcCookie,
        Self::Invitation,
        Self::Admission,
        Self::Mutation,
        Self::Installation,
        Self::BatchSubmission,
        Self::RetainedSubmission,
        Self::RetainedListCursor,
        Self::Approval,
        Self::AgentPrincipal,
        Self::DelegationToken,
        Self::DelegationPair,
        Self::TaskCapability,
        Self::BatchLine,
        Self::ToolInput,
        Self::ToolCall,
        Self::McpEnrollment,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::SamlState => "saml_state",
            Self::SamlCookie => "saml_cookie",
            Self::SamlAssertion => "saml_assertion",
            Self::MfaChallenge => "mfa_challenge",
            Self::MfaRecovery => "mfa_recovery",
            Self::Workload => "workload_identity",
            Self::WorkloadAgent => "workload_agent_identity",
            Self::CacheKey => "cache_key",
            Self::ApiKey => "api_key",
            Self::EndUser => "end_user",
            Self::ManagementToken => "management_token",
            Self::Session => "session",
            Self::RecentAuth => "recent_auth",
            Self::DelegationConsent => "delegation_consent",
            Self::Csrf => "csrf",
            Self::OidcState => "oidc_state",
            Self::OidcCookie => "oidc_cookie",
            Self::Invitation => "invitation",
            Self::Admission => "admission",
            Self::Mutation => "mutation",
            Self::Installation => "installation",
            Self::BatchSubmission => "batch_submission",
            Self::RetainedSubmission => "retained_submission",
            Self::RetainedListCursor => "retained_list_cursor",
            Self::Approval => "agent_approval",
            Self::AgentPrincipal => "agent_principal",
            Self::DelegationToken => "delegation_token",
            Self::DelegationPair => "delegation_pair",
            Self::TaskCapability => "a2a_task_capability",
            Self::BatchLine => "batch_line",
            Self::ToolInput => "tool_input",
            Self::ToolCall => "tool_call",
            Self::McpEnrollment => "mcp_enrollment",
        }
    }
}

impl fmt::Display for DigestPurpose {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum SealPurpose {
    SamlKey,
    SamlFlow,
    ProviderCredential,
    ProviderContinuation,
    MfaTotp,
    MfaWebAuthn,
    NotificationSecret,
    SinkCredential,
    AgentCredential,
    McpCredential,
    McpGrantAccess,
    McpGrantRefresh,
    McpEntraClient,
    McpDelegationSigning,
    McpGrantEnrollment,
    MutationReplay,
    OidcClientSecret,
    OidcFlow,
    ProviderGrantRefresh,
    GrantEnrollment,
    BillingCredential,
    GuardrailCredential,
    ResponseCache,
    ProviderUploadSession,
    WorkflowContinuation,
}

impl SealPurpose {
    pub const ALL: [Self; 25] = [
        Self::SamlKey,
        Self::SamlFlow,
        Self::MfaTotp,
        Self::MfaWebAuthn,
        Self::ProviderCredential,
        Self::ProviderContinuation,
        Self::NotificationSecret,
        Self::MutationReplay,
        Self::OidcClientSecret,
        Self::OidcFlow,
        Self::ProviderGrantRefresh,
        Self::GrantEnrollment,
        Self::SinkCredential,
        Self::McpCredential,
        Self::McpGrantAccess,
        Self::McpGrantRefresh,
        Self::McpGrantEnrollment,
        Self::McpEntraClient,
        Self::McpDelegationSigning,
        Self::BillingCredential,
        Self::GuardrailCredential,
        Self::ResponseCache,
        Self::ProviderUploadSession,
        Self::AgentCredential,
        Self::WorkflowContinuation,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::SamlKey => "saml_key",
            Self::SamlFlow => "saml_flow",
            Self::ProviderCredential => "provider_credential",
            Self::ProviderContinuation => "provider_continuation",
            Self::MfaTotp => "mfa_totp",
            Self::MfaWebAuthn => "mfa_webauthn",
            Self::NotificationSecret => "notification_secret",
            Self::SinkCredential => "sink_credential",
            Self::AgentCredential => "agent_credential",
            Self::McpCredential => "mcp_credential",
            Self::McpGrantAccess => "mcp_grant_access",
            Self::McpGrantRefresh => "mcp_grant_refresh",
            Self::McpEntraClient => "mcp_entra_client",
            Self::McpDelegationSigning => "mcp_delegation_signing",
            Self::McpGrantEnrollment => "mcp_grant_enrollment",
            Self::MutationReplay => "mutation_replay",
            Self::OidcClientSecret => "oidc_client",
            Self::OidcFlow => "oidc_flow",
            Self::ProviderGrantRefresh => "provider_grant_refresh",
            Self::GrantEnrollment => "grant_enrollment",
            Self::BillingCredential => "billing_credential",
            Self::GuardrailCredential => "guardrail_credential",
            Self::ResponseCache => "response_cache",
            Self::ProviderUploadSession => "provider_upload_session",
            Self::WorkflowContinuation => "workflow_continuation",
        }
    }

    pub fn parse(name: &str) -> Option<Self> {
        Self::ALL
            .iter()
            .copied()
            .find(|purpose| purpose.as_str() == name)
    }
}

impl fmt::Display for SealPurpose {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[cfg(test)]
mod tests {
    use std::collections::HashSet;

    use super::*;

    #[test]
    fn all_digest_and_seal_purpose_names_are_unique_and_parseable() {
        let mut seen = HashSet::new();
        for purpose in DigestPurpose::ALL {
            assert!(seen.insert(purpose.as_str()));
        }
        for purpose in SealPurpose::ALL {
            assert!(seen.insert(purpose.as_str()));
            assert_eq!(SealPurpose::parse(purpose.as_str()), Some(purpose));
        }
        assert_eq!(SealPurpose::parse("unknown"), None);
    }
}
