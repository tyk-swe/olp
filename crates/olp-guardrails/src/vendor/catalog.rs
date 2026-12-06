use olp_domain::guardrail::Phase;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum VendorType {
    Aim,
    Akto,
    Alice,
    Aporia,
    AzureContentSafety,
    AzurePromptShields,
    Bedrock,
    CatoNetworks,
    CiscoAiDefense,
    Compresr,
    Conduct,
    CrowdstrikeAidr,
    Deepkeep,
    DynamoAi,
    EnkryptAi,
    GenericGuardrailApi,
    Grayswan,
    GuardrailsAi,
    Headroom,
    Hiddenlayer,
    IbmGuardrails,
    Javelin,
    Lakera,
    LakeraV1,
    Lasso,
    MicrosoftPurview,
    ModelArmor,
    Noma,
    NomaV2,
    Onyx,
    OpenAiModeration,
    Ovalix,
    Pangea,
    PanwPrismaAirs,
    Pillar,
    Presidio,
    PromptSecurity,
    PromptGuard,
    QostodianNexus,
    Qualifire,
    RepelloAi,
    Rubrik,
    Singulr,
    Straiker,
    VigilGuard,
    Xecguard,
    ZscalerAiGuard,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum PhaseSupport {
    All,
    Inputs,
    SyncInput,
}

impl PhaseSupport {
    pub const fn supports(self, phase: Phase) -> bool {
        match self {
            Self::All => true,
            Self::Inputs => matches!(phase, Phase::Input | Phase::InputParallel),
            Self::SyncInput => matches!(phase, Phase::Input),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct VendorInfo {
    pub kind: VendorType,
    pub name: &'static str,
    pub category: &'static str,
    pub transforms: bool,
    pub compresses: bool,
    pub phases: PhaseSupport,
}

impl VendorInfo {
    pub const fn supports(self, phase: Phase) -> bool {
        self.phases.supports(phase)
    }
}

const fn v(
    kind: VendorType,
    name: &'static str,
    category: &'static str,
    transforms: bool,
    compresses: bool,
    phases: PhaseSupport,
) -> VendorInfo {
    VendorInfo {
        kind,
        name,
        category,
        transforms,
        compresses,
        phases,
    }
}

use PhaseSupport::{All, Inputs, SyncInput};
use VendorType as V;

pub const VENDOR_TABLE: &[VendorInfo] = &[
    v(V::Aim, "aim", "aim.policy", true, false, All),
    v(V::Akto, "akto", "akto.policy", false, false, All),
    v(V::Alice, "alice", "alice.policy", true, false, All),
    v(V::Aporia, "aporia", "aporia.policy", false, false, All),
    v(
        V::AzureContentSafety,
        "azure.content_safety",
        "vendor.content_safety",
        false,
        false,
        All,
    ),
    v(
        V::AzurePromptShields,
        "azure.prompt_shields",
        "vendor.prompt_attack",
        false,
        false,
        All,
    ),
    v(V::Bedrock, "bedrock", "vendor.bedrock", true, false, All),
    v(
        V::CatoNetworks,
        "cato_networks",
        "cato.policy",
        true,
        false,
        All,
    ),
    v(
        V::CiscoAiDefense,
        "cisco_ai_defense",
        "cisco_ai_defense.policy",
        true,
        false,
        All,
    ),
    v(
        V::Compresr,
        "compresr",
        "compresr.compression",
        true,
        true,
        SyncInput,
    ),
    v(
        V::Conduct,
        "conduct",
        "conduct.policy",
        false,
        false,
        Inputs,
    ),
    v(
        V::CrowdstrikeAidr,
        "crowdstrike_aidr",
        "crowdstrike_aidr.policy",
        true,
        false,
        All,
    ),
    v(V::Deepkeep, "deepkeep", "deepkeep.policy", true, false, All),
    v(
        V::DynamoAi,
        "dynamoai",
        "dynamoai.policy",
        false,
        false,
        All,
    ),
    v(
        V::EnkryptAi,
        "enkryptai",
        "enkryptai.policy",
        false,
        false,
        All,
    ),
    v(
        V::GenericGuardrailApi,
        "generic_guardrail_api",
        "vendor.generic_guardrail_api",
        true,
        false,
        All,
    ),
    v(
        V::Grayswan,
        "grayswan",
        "grayswan.policy",
        false,
        false,
        All,
    ),
    v(
        V::GuardrailsAi,
        "guardrails_ai",
        "guardrails_ai.validation",
        true,
        false,
        All,
    ),
    v(
        V::Headroom,
        "headroom",
        "headroom.compression",
        true,
        true,
        SyncInput,
    ),
    v(
        V::Hiddenlayer,
        "hiddenlayer",
        "hiddenlayer.policy",
        true,
        false,
        All,
    ),
    v(
        V::IbmGuardrails,
        "ibm_guardrails",
        "ibm_guardrails.policy",
        false,
        false,
        All,
    ),
    v(
        V::Javelin,
        "javelin",
        "javelin.policy",
        false,
        false,
        Inputs,
    ),
    v(V::Lakera, "lakera", "vendor.lakera", false, false, All),
    v(
        V::LakeraV1,
        "lakera_v1",
        "lakera.prompt_injection",
        false,
        false,
        Inputs,
    ),
    v(V::Lasso, "lasso", "lasso.policy", true, false, All),
    v(
        V::MicrosoftPurview,
        "microsoft_purview",
        "microsoft_purview.policy",
        false,
        false,
        All,
    ),
    v(
        V::ModelArmor,
        "model_armor",
        "vendor.model_armor",
        false,
        false,
        All,
    ),
    v(V::Noma, "noma", "noma.policy", true, false, All),
    v(V::NomaV2, "noma_v2", "noma_v2.policy", true, false, All),
    v(V::Onyx, "onyx", "onyx.policy", false, false, All),
    v(
        V::OpenAiModeration,
        "openai_moderation",
        "vendor.openai_moderation",
        false,
        false,
        All,
    ),
    v(V::Ovalix, "ovalix", "ovalix.policy", true, false, All),
    v(V::Pangea, "pangea", "pangea.policy", true, false, All),
    v(
        V::PanwPrismaAirs,
        "panw_prisma_airs",
        "panw_prisma_airs.policy",
        true,
        false,
        All,
    ),
    v(V::Pillar, "pillar", "pillar.policy", true, false, All),
    v(V::Presidio, "presidio", "vendor.presidio", true, false, All),
    v(
        V::PromptSecurity,
        "prompt_security",
        "prompt_security.policy",
        true,
        false,
        All,
    ),
    v(
        V::PromptGuard,
        "promptguard",
        "promptguard.policy",
        true,
        false,
        All,
    ),
    v(
        V::QostodianNexus,
        "qostodian_nexus",
        "qostodian_nexus.policy",
        true,
        false,
        All,
    ),
    v(
        V::Qualifire,
        "qualifire",
        "qualifire.policy",
        false,
        false,
        All,
    ),
    v(
        V::RepelloAi,
        "repelloai",
        "repelloai.policy",
        false,
        false,
        All,
    ),
    v(V::Rubrik, "rubrik", "rubrik.policy", false, false, All),
    v(V::Singulr, "singulr", "singulr.policy", false, false, All),
    v(V::Straiker, "straiker", "straiker.policy", true, false, All),
    v(
        V::VigilGuard,
        "vigil_guard",
        "vigil_guard.policy",
        true,
        false,
        All,
    ),
    v(
        V::Xecguard,
        "xecguard",
        "xecguard.policy",
        false,
        false,
        All,
    ),
    v(
        V::ZscalerAiGuard,
        "zscaler_ai_guard",
        "zscaler_ai_guard.policy",
        false,
        false,
        All,
    ),
];

pub fn lookup(name: &str) -> Option<VendorInfo> {
    VENDOR_TABLE
        .iter()
        .find(|entry| entry.name == name)
        .copied()
}
