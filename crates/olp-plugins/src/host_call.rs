use wasmtime::{Caller, Extern, ExternType, Linker, Memory, Module, ValType};

use crate::abi::{
    ABI_VERSION, AbiError, AbiRequest, AbiResponse, CAPABILITY_HTTP, CAPABILITY_LOG,
    CODE_INVALID_REQUEST, CODE_UNKNOWN_METHOD, EXPORT_ALLOC, EXPORT_CALL, EXPORT_VERSION,
    HOST_CALL, HOST_MODULE, HttpRequest, LogRecord, pack,
};
use crate::errors::{CODE_ABI_UNSUPPORTED, CODE_MODULE_INVALID, PluginError};
use crate::runtime::{DEFAULT_MAX_MESSAGE_BYTES, StoreState};

const WASI_PREVIEW1_MODULE: &str = "wasi_snapshot_preview1";

pub(crate) fn validate_module_shape(module: &Module) -> Result<(), PluginError> {
    let mut has_version = false;
    let mut has_alloc = false;
    let mut has_call = false;
    let mut has_memory = false;

    for export in module.exports() {
        match export.name() {
            "_start" => {
                return Err(PluginError::refuse(
                    CODE_MODULE_INVALID,
                    "The module is a WASI command. Build the plugin as a reactor.",
                ));
            }
            EXPORT_VERSION => {
                if matches_func_sig(&export.ty(), &[], &[ValType::I32]) {
                    has_version = true;
                }
            }
            EXPORT_ALLOC => {
                if matches_func_sig(&export.ty(), &[ValType::I32], &[ValType::I32]) {
                    has_alloc = true;
                }
            }
            EXPORT_CALL => {
                if matches_func_sig(&export.ty(), &[ValType::I32, ValType::I32], &[ValType::I64]) {
                    has_call = true;
                }
            }
            "memory" => {
                if matches!(export.ty(), ExternType::Memory(_)) {
                    has_memory = true;
                }
            }
            _ => {}
        }
    }

    if !has_version {
        return Err(PluginError::refuse(
            CODE_MODULE_INVALID,
            format!("The module does not export {EXPORT_VERSION}, so it is not a plugin."),
        ));
    }
    if !has_alloc || !has_call || !has_memory {
        return Err(PluginError::refuse(
            CODE_MODULE_INVALID,
            format!(
                "The module does not implement plugin ABI {ABI_VERSION}: it needs its memory, {EXPORT_ALLOC} and {EXPORT_CALL} exported."
            ),
        ));
    }

    for import in module.imports() {
        let mod_name = import.module();
        let field_name = import.name();
        if mod_name == WASI_PREVIEW1_MODULE {
            continue;
        }
        if mod_name == HOST_MODULE
            && field_name == HOST_CALL
            && matches_func_sig(&import.ty(), &[ValType::I32, ValType::I32], &[ValType::I64])
        {
            continue;
        }
        if mod_name == HOST_MODULE {
            return Err(PluginError::refuse(
                CODE_ABI_UNSUPPORTED,
                format!(
                    "The module imports {mod_name}.{field_name}, which plugin ABI {ABI_VERSION} does not provide. It was built for another ABI version."
                ),
            ));
        }
        return Err(PluginError::refuse(
            CODE_MODULE_INVALID,
            format!("The module imports {mod_name}.{field_name}, which OLP does not provide."),
        ));
    }
    Ok(())
}

fn matches_func_sig(ty: &ExternType, params: &[ValType], results: &[ValType]) -> bool {
    let ExternType::Func(func_ty) = ty else {
        return false;
    };
    let actual_params: Vec<ValType> = func_ty.params().collect();
    let actual_results: Vec<ValType> = func_ty.results().collect();
    val_types_match(&actual_params, params) && val_types_match(&actual_results, results)
}

fn val_types_match(actual: &[ValType], expected: &[ValType]) -> bool {
    actual.len() == expected.len()
        && actual.iter().zip(expected.iter()).all(|(a, b)| {
            matches!(
                (a, b),
                (ValType::I32, ValType::I32)
                    | (ValType::I64, ValType::I64)
                    | (ValType::F32, ValType::F32)
                    | (ValType::F64, ValType::F64)
            )
        })
}

pub(crate) fn register_host_call(linker: &mut Linker<StoreState>) -> Result<(), PluginError> {
    linker
        .func_wrap_async(
            HOST_MODULE,
            HOST_CALL,
            |mut caller: Caller<'_, StoreState>, (ptr, len): (i32, i32)| {
                Box::new(async move { execute_host_call(&mut caller, ptr, len).await })
            },
        )
        .map_err(|err| PluginError::Runtime(format!("register host_call failed: {err}")))?;
    Ok(())
}

async fn execute_host_call(
    caller: &mut Caller<'_, StoreState>,
    ptr: i32,
    len: i32,
) -> wasmtime::Result<i64> {
    let Some(memory) = caller.get_export("memory").and_then(Extern::into_memory) else {
        wasmtime::bail!("plugin exports no linear memory");
    };
    let max_msg = caller
        .data()
        .active
        .as_ref()
        .map_or(DEFAULT_MAX_MESSAGE_BYTES, |a| a.max_message_bytes);
    let offset = usize::try_from(u32::from_ne_bytes(ptr.to_ne_bytes())).unwrap_or(usize::MAX);
    let size = usize::try_from(u32::from_ne_bytes(len.to_ne_bytes())).unwrap_or(usize::MAX);

    let response = if size > max_msg {
        AbiResponse {
            result: None,
            error: Some(AbiError::new(
                CODE_INVALID_REQUEST,
                "Capability requests are JSON calls of at most 1 MiB.",
            )),
        }
    } else {
        let mut req_buf = vec![0u8; size];
        memory
            .read(&*caller, offset, &mut req_buf)
            .map_err(|_| wasmtime::format_err!("plugin passed OLP a buffer outside its memory"))?;
        match serde_json::from_slice::<AbiRequest>(&req_buf) {
            Ok(req) => dispatch_capability(caller, req).await,
            Err(_) => AbiResponse {
                result: None,
                error: Some(AbiError::new(
                    CODE_INVALID_REQUEST,
                    "Capability requests are JSON calls of at most 1 MiB.",
                )),
            },
        }
    };

    let reply_bytes = serde_json::to_vec(&response).unwrap_or_else(|_| {
        b"{\"error\":{\"code\":\"internal\",\"message\":\"marshal error\"}}".to_vec()
    });
    write_host_reply(caller, memory, &reply_bytes).await
}

async fn dispatch_capability(
    caller: &mut Caller<'_, StoreState>,
    request: AbiRequest,
) -> AbiResponse {
    match request.method.as_str() {
        CAPABILITY_LOG => {
            let parsed = request
                .params
                .and_then(|val| serde_json::from_value::<LogRecord>(val).ok());
            match parsed {
                None => AbiResponse {
                    result: None,
                    error: Some(AbiError::new(
                        CODE_INVALID_REQUEST,
                        "A log request carries a log record.",
                    )),
                },
                Some(record) => {
                    if let Some(active) = &caller.data().active {
                        active.output.record(record);
                        AbiResponse {
                            result: Some(serde_json::Value::Null),
                            error: None,
                        }
                    } else {
                        no_capability(&request.method)
                    }
                }
            }
        }
        CAPABILITY_HTTP => {
            let grant = caller
                .data()
                .active
                .as_ref()
                .and_then(|active| active.http.clone());
            let Some(grant) = grant else {
                return no_capability(CAPABILITY_HTTP);
            };
            let parsed = request
                .params
                .and_then(|val| serde_json::from_value::<HttpRequest>(val).ok());
            let Some(http_req) = parsed else {
                return AbiResponse {
                    result: None,
                    error: Some(AbiError::new(
                        CODE_INVALID_REQUEST,
                        "An http request carries an HTTP request.",
                    )),
                };
            };
            match grant.execute(http_req).await {
                Ok(resp) => AbiResponse {
                    result: serde_json::to_value(resp).ok(),
                    error: None,
                },
                Err(err) => AbiResponse {
                    result: None,
                    error: Some(err),
                },
            }
        }
        _ => no_capability(&request.method),
    }
}

fn no_capability(name: &str) -> AbiResponse {
    AbiResponse {
        result: None,
        error: Some(AbiError::new(
            CODE_UNKNOWN_METHOD,
            format!("OLP grants this call no capability named {name}."),
        )),
    }
}

async fn write_host_reply(
    caller: &mut Caller<'_, StoreState>,
    memory: Memory,
    reply_bytes: &[u8],
) -> wasmtime::Result<i64> {
    let Some(alloc_func) = caller.get_export(EXPORT_ALLOC).and_then(Extern::into_func) else {
        wasmtime::bail!("plugin exports no olp_alloc");
    };
    let typed_alloc = alloc_func.typed::<i32, i32>(&*caller)?;
    let reply_len = i32::try_from(reply_bytes.len())
        .map_err(|_| wasmtime::format_err!("host reply exceeds i32 length"))?;
    let reply_ptr = typed_alloc.call_async(&mut *caller, reply_len).await?;
    let ptr_u32 = u32::from_ne_bytes(reply_ptr.to_ne_bytes());
    let len_u32 = u32::from_ne_bytes(reply_len.to_ne_bytes());
    memory
        .write(&mut *caller, ptr_u32 as usize, reply_bytes)
        .map_err(|_| wasmtime::format_err!("plugin allocated reply buffer outside its memory"))?;
    let packed = pack(ptr_u32, len_u32);
    Ok(i64::from_ne_bytes(packed.to_ne_bytes()))
}
