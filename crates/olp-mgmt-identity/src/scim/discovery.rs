use axum::response::Response;
use olp_access::PathParams;
use serde::Serialize;

use crate::scim::document::{
    GROUP_EXTENSION, GROUP_SCHEMA, LIST_SCHEMA, ScimError, USER_EXTENSION, USER_SCHEMA,
    is_multi_valued_complex, name_subattributes,
};
use crate::scim::transport::{ScimReply, ScimTransportError, into_scim_response};
use crate::state::IdentityState;

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimMeta {
    #[serde(rename = "resourceType")]
    pub resource_type: String,
    pub location: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimSupported {
    pub supported: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimBulkConfig {
    pub supported: bool,
    #[serde(rename = "maxOperations")]
    pub max_operations: i32,
    #[serde(rename = "maxPayloadSize")]
    pub max_payload_size: i32,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimFilterConfig {
    pub supported: bool,
    #[serde(rename = "maxResults")]
    pub max_results: i32,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimAuthScheme {
    #[serde(rename = "type")]
    pub scheme_type: String,
    pub name: String,
    pub description: String,
    pub primary: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ServiceProviderConfig {
    pub schemas: Vec<String>,
    pub patch: ScimSupported,
    pub bulk: ScimBulkConfig,
    pub filter: ScimFilterConfig,
    #[serde(rename = "changePassword")]
    pub change_password: ScimSupported,
    pub sort: ScimSupported,
    pub etag: ScimSupported,
    #[serde(rename = "authenticationSchemes")]
    pub authentication_schemes: Vec<ScimAuthScheme>,
    pub meta: ScimMeta,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct SchemaAttribute {
    pub name: String,
    #[serde(rename = "type")]
    pub attr_type: String,
    #[serde(rename = "multiValued")]
    pub multi_valued: bool,
    pub required: bool,
    #[serde(rename = "caseExact")]
    pub case_exact: bool,
    pub mutability: String,
    pub returned: String,
    pub uniqueness: String,
    #[serde(rename = "subAttributes", skip_serializing_if = "Vec::is_empty")]
    pub sub_attributes: Vec<SchemaAttribute>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct SchemaDef {
    pub schemas: Vec<String>,
    pub id: String,
    pub name: String,
    pub description: String,
    pub attributes: Vec<SchemaAttribute>,
    pub meta: ScimMeta,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct SchemaExtensionRef {
    pub schema: String,
    pub required: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ResourceType {
    pub schemas: Vec<String>,
    pub id: String,
    pub name: String,
    pub endpoint: String,
    pub schema: String,
    #[serde(rename = "schemaExtensions")]
    pub schema_extensions: Vec<SchemaExtensionRef>,
    pub meta: ScimMeta,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimListResponse<T> {
    pub schemas: Vec<String>,
    #[serde(rename = "totalResults")]
    pub total_results: i64,
    #[serde(rename = "startIndex")]
    pub start_index: i64,
    #[serde(rename = "itemsPerPage")]
    pub items_per_page: usize,
    #[serde(rename = "Resources")]
    pub resources: Vec<T>,
}

fn scim_attribute(name: &str, attr_type: &str, multi: bool, required: bool) -> SchemaAttribute {
    SchemaAttribute {
        name: name.to_owned(),
        attr_type: attr_type.to_owned(),
        multi_valued: multi,
        required,
        case_exact: matches!(name, "externalId" | "id"),
        mutability: "readWrite".to_owned(),
        returned: "default".to_owned(),
        uniqueness: "none".to_owned(),
        sub_attributes: Vec::new(),
    }
}

fn text_attr(name: &str, required: bool) -> SchemaAttribute {
    scim_attribute(name, "string", false, required)
}

fn complex_attr(
    name: &str,
    mutability: &str,
    sub_attributes: Vec<SchemaAttribute>,
) -> SchemaAttribute {
    let mut attr = scim_attribute(name, "complex", is_multi_valued_complex(name), false);
    mutability.clone_into(&mut attr.mutability);
    attr.sub_attributes = sub_attributes;
    attr
}

fn schema_def(
    origin: &str,
    id: &str,
    name: &str,
    description: &str,
    attributes: Vec<SchemaAttribute>,
) -> SchemaDef {
    SchemaDef {
        schemas: vec!["urn:ietf:params:scim:schemas:core:2.0:Schema".to_owned()],
        id: id.to_owned(),
        name: name.to_owned(),
        description: description.to_owned(),
        attributes,
        meta: ScimMeta {
            resource_type: "Schema".to_owned(),
            location: format!("{origin}/scim/v2/Schemas/{id}"),
        },
    }
}

pub fn service_provider_config_for(origin: &str) -> ServiceProviderConfig {
    ServiceProviderConfig {
        schemas: vec![
            "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig".to_owned(),
        ],
        patch: ScimSupported { supported: true },
        bulk: ScimBulkConfig {
            supported: false,
            max_operations: 0,
            max_payload_size: 0,
        },
        filter: ScimFilterConfig {
            supported: true,
            max_results: 200,
        },
        change_password: ScimSupported { supported: false },
        sort: ScimSupported { supported: true },
        etag: ScimSupported { supported: true },
        authentication_schemes: vec![ScimAuthScheme {
            scheme_type: "oauthbearertoken".to_owned(),
            name: "OLP management token".to_owned(),
            description: "Installation-wide management token with access scope; creator authority is rechecked on every request.".to_owned(),
            primary: true,
        }],
        meta: ScimMeta {
            resource_type: "ServiceProviderConfig".to_owned(),
            location: format!("{origin}/scim/v2/ServiceProviderConfig"),
        },
    }
}

pub fn schemas_for(origin: &str) -> Vec<SchemaDef> {
    let name_sub: Vec<SchemaAttribute> = name_subattributes()
        .iter()
        .map(|field| text_attr(field, false))
        .collect();
    let name = complex_attr("name", "readWrite", name_sub);
    let emails = complex_attr(
        "emails",
        "readWrite",
        vec![
            text_attr("value", true),
            text_attr("type", false),
            scim_attribute("primary", "boolean", false, false),
        ],
    );
    let ref_sub = || {
        vec![
            text_attr("value", true),
            text_attr("display", false),
            text_attr("type", false),
            scim_attribute("$ref", "reference", false, false),
        ]
    };
    let groups = complex_attr("groups", "readOnly", ref_sub());
    let members = complex_attr("members", "readWrite", ref_sub());
    let roles = complex_attr(
        "roles",
        "readOnly",
        vec![
            text_attr("value", true),
            scim_attribute("primary", "boolean", false, false),
        ],
    );
    let mut username = text_attr("userName", true);
    "server".clone_into(&mut username.uniqueness);
    let projects = complex_attr(
        "projects",
        "readWrite",
        vec![text_attr("value", true), text_attr("role", true)],
    );
    vec![
        schema_def(
            origin,
            USER_SCHEMA,
            "User",
            "Federated users; userName is a unique email address. Local passwords cannot be provisioned.",
            vec![
                username,
                text_attr("externalId", false),
                text_attr("displayName", false),
                scim_attribute("active", "boolean", false, false),
                name,
                emails,
                groups,
                roles,
            ],
        ),
        schema_def(
            origin,
            GROUP_SCHEMA,
            "Group",
            "Flat groups containing SCIM users.",
            vec![
                text_attr("displayName", true),
                text_attr("externalId", false),
                members,
            ],
        ),
        schema_def(
            origin,
            USER_EXTENSION,
            "OLPUser",
            "Base role and access scope. Group grants can add authority; manual local takeover stops reconciliation.",
            vec![text_attr("role", false), text_attr("accessScope", false)],
        ),
        schema_def(
            origin,
            GROUP_EXTENSION,
            "OLPGroup",
            "Additional role and scope, plus inherited project memberships. Removing a group preserves direct memberships.",
            vec![
                text_attr("role", false),
                text_attr("accessScope", false),
                projects,
            ],
        ),
    ]
}

pub fn resource_types_for(origin: &str) -> Vec<ResourceType> {
    let build = |kind: &str, schema: &str, extension: &str| ResourceType {
        schemas: vec!["urn:ietf:params:scim:schemas:core:2.0:ResourceType".to_owned()],
        id: kind.to_owned(),
        name: kind.to_owned(),
        endpoint: format!("/{kind}s"),
        schema: schema.to_owned(),
        schema_extensions: vec![SchemaExtensionRef {
            schema: extension.to_owned(),
            required: false,
        }],
        meta: ScimMeta {
            resource_type: "ResourceType".to_owned(),
            location: format!("{origin}/scim/v2/ResourceTypes/{kind}"),
        },
    };
    vec![
        build("User", USER_SCHEMA, USER_EXTENSION),
        build("Group", GROUP_SCHEMA, GROUP_EXTENSION),
    ]
}

pub fn discovery_list_reply<T: Serialize>(items: Vec<T>) -> ScimReply<ScimListResponse<T>> {
    let count = items.len();
    ScimReply::ok(ScimListResponse {
        schemas: vec![LIST_SCHEMA.to_owned()],
        total_results: i64::try_from(count).unwrap_or(i64::MAX),
        start_index: 1,
        items_per_page: count,
        resources: items,
    })
}

pub fn handle_service_provider_config(state: &IdentityState) -> Response {
    let cfg = service_provider_config_for(state.access().origin());
    into_scim_response(Ok(ScimReply::ok(cfg)))
}

pub fn handle_schemas_list(state: &IdentityState) -> Response {
    let items = schemas_for(state.access().origin());
    into_scim_response(Ok(discovery_list_reply(items)))
}

pub fn handle_schema_get(state: &IdentityState, params: &PathParams) -> Response {
    let id = params.get("schema_id").unwrap_or_default();
    let result = schemas_for(state.access().origin())
        .into_iter()
        .find(|item| item.id == id)
        .map(ScimReply::ok)
        .ok_or_else(|| {
            ScimTransportError::Scim(ScimError::fail(
                404,
                "",
                "The schema or resource type was not found.",
            ))
        });
    into_scim_response(result)
}

pub fn handle_resource_types_list(state: &IdentityState) -> Response {
    let items = resource_types_for(state.access().origin());
    into_scim_response(Ok(discovery_list_reply(items)))
}

pub fn handle_resource_type_get(state: &IdentityState, params: &PathParams) -> Response {
    let id = params.get("scim_type").unwrap_or_default();
    let result = resource_types_for(state.access().origin())
        .into_iter()
        .find(|item| item.id == id)
        .map(ScimReply::ok)
        .ok_or_else(|| {
            ScimTransportError::Scim(ScimError::fail(
                404,
                "",
                "The schema or resource type was not found.",
            ))
        });
    into_scim_response(result)
}
