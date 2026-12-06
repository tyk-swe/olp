use crate::vendor::VendorType;

#[derive(Clone, Copy)]
pub(crate) enum FieldRule {
    Required,
    Optional,
    Label,
    RequiredLabel,
    Labels,
    Names(usize),
    Text(usize),
    RequiredText(usize),
    Bool,
    UnitFloat,
    NonNegInt,
    JsonObject,
    Enum(&'static [&'static str]),
    StringMap { max_len: usize, max_val: usize },
    UnitFloatMap(&'static [&'static str]),
    Assertions,
    CiscoRules,
}

#[derive(Clone, Copy)]
pub(crate) struct FieldSpec {
    pub(crate) name: &'static str,
    pub(crate) rule: FieldRule,
    pub(crate) mandatory: bool,
}

const fn req(name: &'static str, rule: FieldRule) -> FieldSpec {
    FieldSpec {
        name,
        rule,
        mandatory: true,
    }
}

const fn opt(name: &'static str, rule: FieldRule) -> FieldSpec {
    FieldSpec {
        name,
        rule,
        mandatory: false,
    }
}

const PARAM_SCHEMAS: &[(VendorType, &[FieldSpec])] = &[
    (
        VendorType::Akto,
        &[
            req("account_id", FieldRule::Required),
            req("vxlan_id", FieldRule::Required),
        ],
    ),
    (
        VendorType::CiscoAiDefense,
        &[
            opt("integration_profile_id", FieldRule::Label),
            opt("integration_profile_version", FieldRule::Label),
            opt("integration_tenant_id", FieldRule::Label),
            opt("integration_type", FieldRule::Label),
            opt("enabled_rules", FieldRule::CiscoRules),
        ],
    ),
    (
        VendorType::Compresr,
        &[
            req("query", FieldRule::RequiredText(8192)),
            opt("compression_model_name", FieldRule::Text(256)),
            opt("target_compression_ratio", FieldRule::UnitFloat),
            opt("coarse", FieldRule::Bool),
            opt("dynamic", FieldRule::Bool),
        ],
    ),
    (
        VendorType::Conduct,
        &[
            opt("workspace_id", FieldRule::Optional),
            opt("model", FieldRule::Text(256)),
            opt("provider", FieldRule::Text(256)),
        ],
    ),
    (
        VendorType::CrowdstrikeAidr,
        &[opt("model", FieldRule::Optional)],
    ),
    (
        VendorType::Deepkeep,
        &[req("firewall_id", FieldRule::Required)],
    ),
    (
        VendorType::DynamoAi,
        &[
            opt("model_id", FieldRule::Optional),
            opt("policy_ids", FieldRule::Names(256)),
        ],
    ),
    (
        VendorType::EnkryptAi,
        &[opt("policy_name", FieldRule::Label)],
    ),
    (
        VendorType::Grayswan,
        &[
            opt("violation_threshold", FieldRule::UnitFloat),
            opt("policy_id", FieldRule::Optional),
            opt(
                "reasoning_mode",
                FieldRule::Enum(&["", "off", "hybrid", "thinking"]),
            ),
            opt(
                "categories",
                FieldRule::StringMap {
                    max_len: 32,
                    max_val: 4096,
                },
            ),
        ],
    ),
    (VendorType::Headroom, &[opt("model", FieldRule::Text(4096))]),
    (
        VendorType::OpenAiModeration,
        &[opt("model", FieldRule::Text(4096))],
    ),
    (
        VendorType::Hiddenlayer,
        &[
            opt("project_id", FieldRule::Optional),
            opt("model", FieldRule::Optional),
        ],
    ),
    (
        VendorType::IbmGuardrails,
        &[
            req("detector_id", FieldRule::RequiredLabel),
            opt("orchestrator", FieldRule::Bool),
            opt("score_threshold", FieldRule::UnitFloat),
            opt("detector_params", FieldRule::JsonObject),
        ],
    ),
    (
        VendorType::Javelin,
        &[
            opt("application", FieldRule::Label),
            opt("config", FieldRule::JsonObject),
        ],
    ),
    (
        VendorType::LakeraV1,
        &[opt(
            "category_thresholds",
            FieldRule::UnitFloatMap(&["jailbreak", "prompt_injection"]),
        )],
    ),
    (
        VendorType::Lasso,
        &[
            opt("user_id", FieldRule::Optional),
            opt("mask", FieldRule::Bool),
        ],
    ),
    (
        VendorType::MicrosoftPurview,
        &[
            req("application_id", FieldRule::Required),
            req("application_name", FieldRule::Required),
        ],
    ),
    (VendorType::Noma, &[opt("application_id", FieldRule::Label)]),
    (
        VendorType::NomaV2,
        &[
            opt("application_id", FieldRule::Label),
            opt("gateway_name", FieldRule::Label),
        ],
    ),
    (
        VendorType::Ovalix,
        &[
            req("application_id", FieldRule::Required),
            req("checkpoint_id", FieldRule::Required),
            req("actor", FieldRule::Required),
        ],
    ),
    (
        VendorType::Pangea,
        &[
            opt("input_recipe", FieldRule::Optional),
            opt("output_recipe", FieldRule::Optional),
        ],
    ),
    (
        VendorType::PanwPrismaAirs,
        &[
            opt("profile_id", FieldRule::Label),
            opt("profile_name", FieldRule::Label),
        ],
    ),
    (
        VendorType::Pillar,
        &[
            opt("model", FieldRule::Optional),
            opt("provider", FieldRule::Optional),
        ],
    ),
    (
        VendorType::PromptSecurity,
        &[
            opt("user", FieldRule::Label),
            opt("system_prompt", FieldRule::Text(8192)),
        ],
    ),
    (
        VendorType::QostodianNexus,
        &[
            opt("source", FieldRule::Optional),
            opt("container", FieldRule::Optional),
            opt("identity", FieldRule::Optional),
        ],
    ),
    (
        VendorType::Qualifire,
        &[
            opt("evaluation_id", FieldRule::Text(256)),
            opt("assertions", FieldRule::Assertions),
            opt("prompt_injections", FieldRule::Bool),
            opt("hallucinations_check", FieldRule::Bool),
            opt("grounding_check", FieldRule::Bool),
            opt("pii_check", FieldRule::Bool),
            opt("content_moderation_check", FieldRule::Bool),
        ],
    ),
    (
        VendorType::RepelloAi,
        &[req("asset_id", FieldRule::Required)],
    ),
    (
        VendorType::Singulr,
        &[
            opt("application_id", FieldRule::Optional),
            opt("guardrail_id", FieldRule::Optional),
        ],
    ),
    (
        VendorType::Straiker,
        &[opt("source", FieldRule::Text(4096))],
    ),
    (
        VendorType::Xecguard,
        &[
            opt("model", FieldRule::Label),
            opt("policy_names", FieldRule::Labels),
        ],
    ),
    (
        VendorType::ZscalerAiGuard,
        &[opt("policy_id", FieldRule::NonNegInt)],
    ),
];

pub(crate) fn param_schema(kind: VendorType) -> &'static [FieldSpec] {
    PARAM_SCHEMAS
        .iter()
        .find(|&&(entry_kind, _)| entry_kind == kind)
        .map_or(&[], |&(_, fields)| fields)
}
