use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use wasmtime::{Engine, Instance, Store, Trap};

use crate::abi::{AbiError, AbiResponse, EXPORT_ALLOC, EXPORT_CALL, unpack};
use crate::errors::{CODE_FAILED, PluginError};
use crate::output::CallOutput;
use crate::runtime::{DEFAULT_EPOCH_TICK, RuntimeLimits, StoreState};

pub(crate) async fn invoke_guest_call(
    store: &mut Store<StoreState>,
    instance: Instance,
    payload: &[u8],
    max_message_bytes: usize,
    limits: RuntimeLimits,
    output: &CallOutput,
) -> Result<serde_json::Value, PluginError> {
    let memory = instance
        .get_memory(&mut *store, "memory")
        .ok_or_else(|| PluginError::refuse(CODE_FAILED, "The plugin exports no linear memory."))?;
    let alloc = instance
        .get_typed_func::<i32, i32>(&mut *store, EXPORT_ALLOC)
        .map_err(|_| PluginError::refuse(CODE_FAILED, "The plugin exports no olp_alloc."))?;
    let call = instance
        .get_typed_func::<(i32, i32), i64>(&mut *store, EXPORT_CALL)
        .map_err(|_| PluginError::refuse(CODE_FAILED, "The plugin exports no olp_call."))?;

    let len_i32 = i32::try_from(payload.len())
        .map_err(|_| PluginError::refuse(CODE_FAILED, "The request exceeds the message limit."))?;
    let ptr_i32 = alloc
        .call_async(&mut *store, len_i32)
        .await
        .map_err(|err| map_wasm_trap(&err, limits))?;
    let ptr = usize::try_from(u32::from_ne_bytes(ptr_i32.to_ne_bytes())).unwrap_or(usize::MAX);
    memory.write(&mut *store, ptr, payload).map_err(|_| {
        PluginError::refuse(
            CODE_FAILED,
            "The plugin allocated a buffer outside its memory.",
        )
    })?;

    let packed_i64 = call
        .call_async(&mut *store, (ptr_i32, len_i32))
        .await
        .map_err(|err| map_wasm_trap(&err, limits))?;
    let (res_ptr, res_len) = unpack(u64::from_ne_bytes(packed_i64.to_ne_bytes()));
    if res_len as usize > max_message_bytes {
        return Err(PluginError::refuse(
            CODE_FAILED,
            "The plugin's response exceeds 1 MiB.",
        ));
    }
    let mut response_buf = vec![0u8; res_len as usize];
    memory
        .read(&mut *store, res_ptr as usize, &mut response_buf)
        .map_err(|_| {
            PluginError::refuse(
                CODE_FAILED,
                "The plugin returned a buffer outside its memory.",
            )
        })?;

    let response: AbiResponse = serde_json::from_slice(&response_buf).map_err(|_| {
        PluginError::refuse(
            CODE_FAILED,
            "The plugin answered with something other than a JSON response.",
        )
    })?;
    if let Some(err) = response.error {
        return Err(PluginError::Abi(AbiError {
            code: output.redact(&err.code),
            message: output.redact(&err.message),
        }));
    }
    Ok(response.result.unwrap_or(serde_json::Value::Null))
}

pub(crate) fn map_wasm_trap(err: &wasmtime::Error, limits: RuntimeLimits) -> PluginError {
    if let Some(trap) = err.downcast_ref::<Trap>() {
        match trap {
            Trap::Interrupt => return PluginError::timed_out(limits.timeout),
            Trap::StackOverflow => {
                return PluginError::refuse(
                    CODE_FAILED,
                    format!(
                        "The plugin exhausted its {} KiB stack limit.",
                        limits.max_wasm_stack >> 10
                    ),
                );
            }
            _ => {}
        }
    }
    PluginError::refuse(
        CODE_FAILED,
        "The plugin stopped: it trapped, exited or exhausted its memory limit.",
    )
}

pub(crate) fn spawn_epoch_ticker(engine: Engine, tick: Duration, stop: Arc<AtomicBool>) {
    let tick = if tick.is_zero() {
        DEFAULT_EPOCH_TICK
    } else {
        tick
    };
    let _ = std::thread::Builder::new()
        .name("olp-wasm-epoch".to_owned())
        .spawn(move || {
            while !stop.load(Ordering::Acquire) {
                std::thread::sleep(tick);
                engine.increment_epoch();
            }
        });
}
