use std::collections::BTreeMap;

use olp_plugins::abi::{
    AbiError, CODE_INVALID_REQUEST, CODE_STATE_MISMATCH, GRANT_INPUT_SECRET, Grant,
    GrantAuthentication, GrantAuthorization, GrantExchange, GrantStart, Hosting, Manifest, Profile,
    SignRequest, SignResult,
};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

pub const OPENCODE_GO_PROFILE: &str = "opencode-go";
pub const OPENCODE_GO_UPSTREAM: &str = "https://opencode.ai/zen/go/v1";
pub const OPENCODE_GO_KEY_PAGE: &str = "https://opencode.ai/auth";

pub const ZAI_PROFILE: &str = "zai-coding-plan";
pub const ZAI_UPSTREAM: &str = "https://api.z.ai/api";
pub const ZAI_KEY_PAGE: &str = "https://z.ai/manage-apikey/apikey-list";

pub const BIGMODEL_PROFILE: &str = "bigmodel-coding-plan";
pub const BIGMODEL_UPSTREAM: &str = "https://open.bigmodel.cn/api";
pub const BIGMODEL_KEY_PAGE: &str = "https://open.bigmodel.cn/usercenter/apikeys";

pub const MINIMAX_PROFILE: &str = "minimax-plan";
pub const MINIMAX_UPSTREAM: &str = "https://api.minimax.io";
pub const MINIMAX_KEY_PAGE: &str = "https://platform.minimax.io/console/plan";

pub const MINIMAX_CN_PROFILE: &str = "minimax-plan-cn";
pub const MINIMAX_CN_UPSTREAM: &str = "https://api.minimax.cn";
pub const MINIMAX_CN_KEY_PAGE: &str = "https://platform.minimax.cn/console/plan";

pub const KIMI_PROFILE: &str = "kimi-code";
pub const KIMI_UPSTREAM: &str = "https://api.kimi.ai/coding";
pub const KIMI_KEY_PAGE: &str = "https://www.kimi.ai/code/console";

pub const KIMI_CN_PROFILE: &str = "kimi-code-cn";
pub const KIMI_CN_UPSTREAM: &str = "https://api.kimi.com/coding";
pub const KIMI_CN_KEY_PAGE: &str = "https://www.kimi.com/code/console";

pub const QWEN_TOKEN_PLAN_PROFILE: &str = "qwen-token-plan";
pub const QWEN_TOKEN_PLAN_UPSTREAM: &str = "https://token-plan.ap-southeast-1.maas.aliyuncs.com";
pub const QWEN_TOKEN_PLAN_KEY_PAGE: &str =
    "https://modelstudio.console.alibabacloud.com/ap-southeast-1/subscription/overview";

pub const QWEN_TOKEN_PLAN_CN_PROFILE: &str = "qwen-token-plan-cn";
pub const QWEN_TOKEN_PLAN_CN_UPSTREAM: &str = "https://token-plan.cn-beijing.maas.aliyuncs.com";
pub const QWEN_TOKEN_PLAN_CN_KEY_PAGE: &str =
    "https://bailian.console.aliyun.com/cn-beijing/subscription/overview";

#[derive(Debug, Clone)]
pub struct PlanAdapter {
    manifest_fn: fn() -> Manifest,
    key_pages: BTreeMap<&'static str, &'static str>,
    key_prefix: &'static str,
    key_hint: &'static str,
}

#[derive(Serialize, Deserialize)]
struct PlanSession {
    profile: String,
}

pub fn opencode_go() -> PlanAdapter {
    PlanAdapter {
        manifest_fn: opencode_go_manifest,
        key_pages: BTreeMap::from([(OPENCODE_GO_PROFILE, OPENCODE_GO_KEY_PAGE)]),
        key_prefix: "",
        key_hint: "",
    }
}

pub fn zai() -> PlanAdapter {
    PlanAdapter {
        manifest_fn: zai_manifest,
        key_pages: BTreeMap::from([
            (ZAI_PROFILE, ZAI_KEY_PAGE),
            (BIGMODEL_PROFILE, BIGMODEL_KEY_PAGE),
        ]),
        key_prefix: "",
        key_hint: "",
    }
}

pub fn minimax() -> PlanAdapter {
    PlanAdapter {
        manifest_fn: minimax_manifest,
        key_pages: BTreeMap::from([
            (MINIMAX_PROFILE, MINIMAX_KEY_PAGE),
            (MINIMAX_CN_PROFILE, MINIMAX_CN_KEY_PAGE),
        ]),
        key_prefix: "sk-cp-",
        key_hint: "Paste the plan's Subscription Key, which starts with sk-cp-, not a pay-as-you-go API key.",
    }
}

pub fn kimi() -> PlanAdapter {
    PlanAdapter {
        manifest_fn: kimi_manifest,
        key_pages: BTreeMap::from([
            (KIMI_PROFILE, KIMI_KEY_PAGE),
            (KIMI_CN_PROFILE, KIMI_CN_KEY_PAGE),
        ]),
        key_prefix: "",
        key_hint: "",
    }
}

pub fn qwen_token_plan() -> PlanAdapter {
    PlanAdapter {
        manifest_fn: qwen_token_plan_manifest,
        key_pages: BTreeMap::from([
            (QWEN_TOKEN_PLAN_PROFILE, QWEN_TOKEN_PLAN_KEY_PAGE),
            (QWEN_TOKEN_PLAN_CN_PROFILE, QWEN_TOKEN_PLAN_CN_KEY_PAGE),
        ]),
        key_prefix: "sk-sp-",
        key_hint: "Paste the Token Plan key, which starts with sk-sp-, not a pay-as-you-go API key.",
    }
}

pub fn opencode_go_manifest() -> Manifest {
    Manifest {
        name: "opencode-go".to_owned(),
        version: "0.1.0".to_owned(),
        description: "OpenCode Go API-key enrollment for OLP code-mode. Enrollment does not qualify inference.".to_owned(),
        origins: vec!["https://opencode.ai".to_owned()],
        profiles: vec![plan_profile(
            OPENCODE_GO_PROFILE,
            "OpenCode Go subscription (code-mode only)",
            OPENCODE_GO_UPSTREAM,
        )],
        ..Manifest::default()
    }
}

pub fn zai_manifest() -> Manifest {
    Manifest {
        name: "zai-coding".to_owned(),
        version: "0.1.0".to_owned(),
        description: "Z.ai GLM Coding Plan API-key enrollment for OLP code-mode. Enrollment does not qualify inference.".to_owned(),
        origins: vec![
            "https://api.z.ai".to_owned(),
            "https://open.bigmodel.cn".to_owned(),
            "https://z.ai".to_owned(),
        ],
        profiles: vec![
            plan_profile(ZAI_PROFILE, "GLM Coding Plan, Z.ai (code-mode only)", ZAI_UPSTREAM),
            plan_profile(
                BIGMODEL_PROFILE,
                "GLM Coding Plan, BigModel (code-mode only)",
                BIGMODEL_UPSTREAM,
            ),
        ],
        ..Manifest::default()
    }
}

pub fn minimax_manifest() -> Manifest {
    Manifest {
        name: "minimax-plan".to_owned(),
        version: "0.1.0".to_owned(),
        description: "MiniMax M Plan API-key enrollment for OLP code-mode. Enrollment does not qualify inference.".to_owned(),
        origins: vec![
            "https://api.minimax.io".to_owned(),
            "https://api.minimax.cn".to_owned(),
            "https://platform.minimax.io".to_owned(),
            "https://platform.minimax.cn".to_owned(),
        ],
        profiles: vec![
            plan_profile(MINIMAX_PROFILE, "MiniMax M Plan (code-mode only)", MINIMAX_UPSTREAM),
            plan_profile(
                MINIMAX_CN_PROFILE,
                "MiniMax M Plan, mainland China (code-mode only)",
                MINIMAX_CN_UPSTREAM,
            ),
        ],
        ..Manifest::default()
    }
}

pub fn kimi_manifest() -> Manifest {
    Manifest {
        name: "kimi-code".to_owned(),
        version: "0.1.0".to_owned(),
        description:
            "Kimi Code API-key enrollment for OLP code-mode. Enrollment does not qualify inference."
                .to_owned(),
        origins: vec![
            "https://api.kimi.ai".to_owned(),
            "https://api.kimi.com".to_owned(),
            "https://www.kimi.ai".to_owned(),
            "https://www.kimi.com".to_owned(),
        ],
        profiles: vec![
            plan_profile(KIMI_PROFILE, "Kimi Code (code-mode only)", KIMI_UPSTREAM),
            plan_profile(
                KIMI_CN_PROFILE,
                "Kimi Code, mainland China (code-mode only)",
                KIMI_CN_UPSTREAM,
            ),
        ],
        ..Manifest::default()
    }
}

pub fn qwen_token_plan_manifest() -> Manifest {
    Manifest {
        name: "qwen-token-plan".to_owned(),
        version: "0.1.0".to_owned(),
        description: "Alibaba Model Studio Token Plan Team Edition API-key enrollment for OLP code-mode. Enrollment does not qualify inference.".to_owned(),
        origins: vec![
            "https://token-plan.ap-southeast-1.maas.aliyuncs.com".to_owned(),
            "https://token-plan.cn-beijing.maas.aliyuncs.com".to_owned(),
            "https://modelstudio.console.alibabacloud.com".to_owned(),
            "https://bailian.console.aliyun.com".to_owned(),
        ],
        profiles: vec![
            plan_profile(
                QWEN_TOKEN_PLAN_PROFILE,
                "Qwen Token Plan Team Edition (code-mode only)",
                QWEN_TOKEN_PLAN_UPSTREAM,
            ),
            plan_profile(
                QWEN_TOKEN_PLAN_CN_PROFILE,
                "Qwen Token Plan Team Edition, mainland China (code-mode only)",
                QWEN_TOKEN_PLAN_CN_UPSTREAM,
            ),
        ],
        ..Manifest::default()
    }
}

fn plan_profile(id: &str, label: &str, address: &str) -> Profile {
    Profile {
        id: id.to_owned(),
        label: label.to_owned(),
        dialect: "openai-chat".to_owned(),
        signing: true,
        grant: Some(GrantAuthentication {
            input: GRANT_INPUT_SECRET.to_owned(),
            ..GrantAuthentication::default()
        }),
        hosting: Hosting {
            address: address.to_owned(),
            headers: BTreeMap::from([(
                "Authorization".to_owned(),
                "Bearer {credential}".to_owned(),
            )]),
            ..Hosting::default()
        },
        ..Profile::default()
    }
}

impl PlanAdapter {
    pub fn manifest(&self) -> Manifest {
        (self.manifest_fn)()
    }

    pub fn start_grant(&self, start: &GrantStart) -> Result<GrantAuthorization, AbiError> {
        let Some(&page) = self.key_pages.get(start.profile.as_str()) else {
            return Err(AbiError::new(
                CODE_INVALID_REQUEST,
                "This plugin has no such profile.",
            ));
        };
        let session = serde_json::to_string(&PlanSession {
            profile: start.profile.clone(),
        })
        .map_err(|_| AbiError::new(CODE_INVALID_REQUEST, "Failed to encode enrollment state."))?;
        Ok(GrantAuthorization {
            url: page.to_owned(),
            device: None,
            session,
        })
    }

    pub fn exchange_grant(&self, exchange: &GrantExchange) -> Result<Grant, AbiError> {
        let parsed: Result<PlanSession, _> = serde_json::from_str(&exchange.session);
        let Ok(session) = parsed else {
            return Err(AbiError::new(
                CODE_STATE_MISMATCH,
                "This enrollment belongs to another profile. Start enrollment again.",
            ));
        };
        if session.profile != exchange.profile
            || !self.key_pages.contains_key(session.profile.as_str())
        {
            return Err(AbiError::new(
                CODE_STATE_MISMATCH,
                "This enrollment belongs to another profile. Start enrollment again.",
            ));
        }
        let key = exchange.input.trim();
        if !valid_key(key) {
            return Err(AbiError::new(
                CODE_INVALID_REQUEST,
                "Paste the API key the vendor's key page issued, not an OLP key or a URL.",
            ));
        }
        if !self.key_prefix.is_empty() && !key.starts_with(self.key_prefix) {
            return Err(AbiError::new(CODE_INVALID_REQUEST, self.key_hint));
        }
        Ok(Grant {
            access_token: key.to_owned(),
            principal: principal(&exchange.profile, key),
            ..Grant::default()
        })
    }

    pub fn sign(&self, _req: &SignRequest) -> Result<SignResult, AbiError> {
        Err(AbiError::new(
            "code_mode_required",
            "Use a published code-mode route; ordinary inference and synthetic probes are disabled.",
        ))
    }
}

pub fn principal(profile_id: &str, key: &str) -> String {
    let mut hasher = Sha256::new();
    hasher.update(b"olp-code-key\x00");
    hasher.update(profile_id.as_bytes());
    hasher.update([0]);
    hasher.update(key.as_bytes());
    format!("{profile_id}:{}", hex::encode(hasher.finalize()))
}

pub fn valid_key(key: &str) -> bool {
    (16..=512).contains(&key.len())
        && !key.starts_with("olp_")
        && !key.contains("://")
        && key.bytes().all(|b| (0x21..=0x7e).contains(&b))
}
