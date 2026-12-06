use serde::Serialize;

pub const REVISION: &str = "retained-resources-1";
pub const LITERAL: &str = "@literal";
pub const OPAQUE: &str = "@opaque";

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Family {
    pub operation: &'static str,
    pub surface: &'static str,
    pub path: &'static str,
    pub kind: &'static str,
    pub identity: &'static str,
    pub collection: &'static str,
    pub providers: &'static [&'static str],
    pub methods: &'static [&'static str],
    pub children: &'static [Family],
    pub metered: bool,
}

const FINE_TUNING_CHILDREN: &[Family] = &[
    Family {
        operation: "",
        surface: "",
        path: "events",
        kind: "fine_tuning_event",
        identity: "id",
        collection: "data",
        providers: &[],
        methods: &["list"],
        children: &[],
        metered: false,
    },
    Family {
        operation: "",
        surface: "",
        path: "checkpoints",
        kind: "fine_tuning_checkpoint",
        identity: "id",
        collection: "data",
        providers: &[],
        methods: &["list"],
        children: &[],
        metered: false,
    },
];

const VECTOR_STORE_BATCH_CHILDREN: &[Family] = &[Family {
    operation: "",
    surface: "",
    path: "files",
    kind: "vector_store_file",
    identity: "id",
    collection: "data",
    providers: &[],
    methods: &["list"],
    children: &[],
    metered: false,
}];

const VECTOR_STORE_CHILDREN: &[Family] = &[
    Family {
        operation: "",
        surface: "",
        path: "files",
        kind: "vector_store_file",
        identity: "id",
        collection: "data",
        providers: &[],
        methods: &["create", "list", "get", "delete"],
        children: &[],
        metered: true,
    },
    Family {
        operation: "",
        surface: "",
        path: "file_batches",
        kind: "vector_store_batch",
        identity: "id",
        collection: "data",
        providers: &[],
        methods: &["create", "get", "cancel"],
        children: VECTOR_STORE_BATCH_CHILDREN,
        metered: true,
    },
];

const CONVERSATION_CHILDREN: &[Family] = &[Family {
    operation: "",
    surface: "",
    path: "items",
    kind: "conversation_item",
    identity: "id",
    collection: "data",
    providers: &[],
    methods: &["create", "list", "get", "delete"],
    children: &[],
    metered: false,
}];

const CONTAINER_CHILDREN: &[Family] = &[Family {
    operation: "",
    surface: "",
    path: "files",
    kind: "container_file",
    identity: "id",
    collection: "data",
    providers: &[],
    methods: &["create", "list", "get", "delete", "content"],
    children: &[],
    metered: true,
}];

const EVAL_RUN_CHILDREN: &[Family] = &[Family {
    operation: "",
    surface: "",
    path: "output_items",
    kind: "eval_output_item",
    identity: "id",
    collection: "data",
    providers: &[],
    methods: &["list", "get"],
    children: &[],
    metered: false,
}];

const EVAL_CHILDREN: &[Family] = &[Family {
    operation: "",
    surface: "",
    path: "runs",
    kind: "eval_run",
    identity: "id",
    collection: "data",
    providers: &[],
    methods: &["create", "list", "get", "cancel", "delete"],
    children: EVAL_RUN_CHILDREN,
    metered: true,
}];

const SKILL_CHILDREN: &[Family] = &[Family {
    operation: "",
    surface: "",
    path: "versions",
    kind: "skill_version",
    identity: "id",
    collection: "data",
    providers: &[],
    methods: &["create", "list", "get", "delete"],
    children: &[],
    metered: false,
}];

pub const FAMILIES: &[Family] = &[
    Family {
        operation: "fine_tuning",
        surface: "openai",
        path: "/v1/fine_tuning/jobs",
        kind: "fine_tuning_job",
        identity: "id",
        collection: "data",
        providers: &["openai", "azure_openai"],
        methods: &["create", "list", "get", "cancel"],
        children: FINE_TUNING_CHILDREN,
        metered: true,
    },
    Family {
        operation: "vector_store",
        surface: "openai",
        path: "/v1/vector_stores",
        kind: "vector_store",
        identity: "id",
        collection: "data",
        providers: &["openai", "azure_openai"],
        methods: &["create", "list", "get", "update", "delete"],
        children: VECTOR_STORE_CHILDREN,
        metered: true,
    },
    Family {
        operation: "conversation",
        surface: "openai",
        path: "/v1/conversations",
        kind: "conversation",
        identity: "id",
        collection: "data",
        providers: &["openai"],
        methods: &["create", "get", "update", "delete"],
        children: CONVERSATION_CHILDREN,
        metered: false,
    },
    Family {
        operation: "container",
        surface: "openai",
        path: "/v1/containers",
        kind: "container",
        identity: "id",
        collection: "data",
        providers: &["openai", "azure_openai"],
        methods: &["create", "list", "get", "delete"],
        children: CONTAINER_CHILDREN,
        metered: true,
    },
    Family {
        operation: "eval",
        surface: "openai",
        path: "/v1/evals",
        kind: "eval",
        identity: "id",
        collection: "data",
        providers: &["openai"],
        methods: &["create", "list", "get", "update", "delete"],
        children: EVAL_CHILDREN,
        metered: false,
    },
    Family {
        operation: "skill",
        surface: "anthropic",
        path: "/anthropic/v1/skills",
        kind: "skill",
        identity: "id",
        collection: "data",
        providers: &["anthropic"],
        methods: &["create", "list", "get", "delete"],
        children: SKILL_CHILDREN,
        metered: false,
    },
    Family {
        operation: "context_cache",
        surface: "gemini",
        path: "/gemini/v1beta/cachedContents",
        kind: "context_cache",
        identity: "name",
        collection: "cachedContents",
        providers: &["gemini"],
        methods: &["create", "list", "get", "patch", "delete"],
        children: &[],
        metered: true,
    },
    Family {
        operation: "agent_resource",
        surface: "gemini",
        path: "/gemini/v1beta/agents",
        kind: "agent_resource",
        identity: "id",
        collection: "agents",
        providers: &["gemini"],
        methods: &["create", "list", "get", "delete"],
        children: &[],
        metered: false,
    },
    Family {
        operation: "fine_tuning",
        surface: "native",
        path: "/native/vertex-tuning/jobs",
        kind: "vertex_tuning_job",
        identity: "name",
        collection: "tuningJobs",
        providers: &["vertex_ai"],
        methods: &["create", "list", "get", "cancel"],
        children: &[],
        metered: true,
    },
];

pub fn is_operation(op: &str) -> bool {
    op == "retrieval" || FAMILIES.iter().any(|f| f.operation == op)
}

pub fn supports(kind: &str, operation: &str, surface: &str, mode: &str) -> bool {
    if mode != "unary" {
        return false;
    }
    if operation == "retrieval" {
        return surface == "openai"
            && matches!(
                kind,
                "openai" | "azure_openai" | "bedrock" | "vertex_ai" | "azure_ai_search"
            );
    }
    FAMILIES
        .iter()
        .any(|f| f.operation == operation && f.surface == surface && f.providers.contains(&kind))
}

pub fn kinds() -> Vec<&'static str> {
    let mut out = Vec::new();
    collect_kinds(FAMILIES, &mut out);
    out
}

fn collect_kinds(families: &'static [Family], out: &mut Vec<&'static str>) {
    for family in families {
        if !out.contains(&family.kind) {
            out.push(family.kind);
        }
        collect_kinds(family.children, out);
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Endpoint {
    pub operation: &'static str,
    pub surface: &'static str,
    pub kind: &'static str,
    pub identity: &'static str,
    pub collection: &'static str,
    pub providers: &'static [&'static str],
    pub metered: bool,
    pub action: &'static str,
    pub method: &'static str,
    pub pattern: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub ancestors: Vec<&'static str>,
}

pub fn endpoints() -> Vec<Endpoint> {
    let mut out = Vec::new();
    for family in FAMILIES {
        collect_endpoints(
            family,
            family.operation,
            family.surface,
            family.providers,
            family.path,
            &[],
            &mut out,
        );
    }
    out
}

fn collect_endpoints(
    family: &'static Family,
    operation: &'static str,
    surface: &'static str,
    providers: &'static [&'static str],
    path: &str,
    parents: &[&'static str],
    out: &mut Vec<Endpoint>,
) {
    for &action in family.methods {
        let (method, suffix) = match action {
            "create" => ("POST", ""),
            "get" => ("GET", "/{id}"),
            "update" => ("POST", "/{id}"),
            "patch" => ("PATCH", "/{id}"),
            "delete" => ("DELETE", "/{id}"),
            "cancel" => ("POST", "/{id}/cancel"),
            "content" => ("GET", "/{id}/content"),
            _ => ("GET", ""),
        };
        out.push(Endpoint {
            operation,
            surface,
            kind: family.kind,
            identity: family.identity,
            collection: family.collection,
            providers,
            metered: family.metered,
            action,
            method,
            pattern: format!("{path}{suffix}"),
            ancestors: parents.to_vec(),
        });
    }
    for child in family.children {
        let mut next_parents = parents.to_vec();
        next_parents.push(family.kind);
        let child_path = format!("{path}/{{parent{}}}/{}", parents.len(), child.path);
        collect_endpoints(
            child,
            operation,
            surface,
            providers,
            &child_path,
            &next_parents,
            out,
        );
    }
}

pub fn is_inline_header_dictionary(path: &str) -> bool {
    let parts: Vec<&str> = path.trim_start_matches('/').split('/').collect();
    if parts.len() == 3 && parts[0] == "tools" && parts[2] == "headers" {
        return parts[1].parse::<usize>().is_ok();
    }
    if matches!(parts.len(), 5 | 6)
        && parts[0] == "base_environment"
        && parts[1] == "network"
        && parts[2] == "allowlist"
        && parts[4] == "transform"
    {
        if parts[3].parse::<usize>().is_err() {
            return false;
        }
        return parts.len() == 5 || parts[5].parse::<usize>().is_ok();
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn supports_matrix_and_endpoint_generation() {
        assert!(is_operation("retrieval"));
        assert!(is_operation("vector_store"));
        assert!(!is_operation("unknown"));

        assert!(supports("openai", "vector_store", "openai", "unary"));
        assert!(!supports("openai", "vector_store", "openai", "stream"));
        assert!(supports("bedrock", "retrieval", "openai", "unary"));
        assert!(!supports("anthropic", "retrieval", "openai", "unary"));

        let eps = endpoints();
        assert!(eps.iter().any(|e| {
            e.method == "GET"
                && e.pattern == "/v1/vector_stores/{parent0}/file_batches/{parent1}/files"
                && e.ancestors == vec!["vector_store", "vector_store_batch"]
        }));
        assert!(kinds().contains(&"vertex_tuning_job"));
    }

    #[test]
    fn detects_inline_header_dictionaries() {
        assert!(is_inline_header_dictionary("/tools/0/headers"));
        assert!(!is_inline_header_dictionary("/tools/notnum/headers"));
        assert!(is_inline_header_dictionary(
            "/base_environment/network/allowlist/0/transform/1"
        ));
    }
}
