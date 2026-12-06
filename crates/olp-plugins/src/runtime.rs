use std::future::Future;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use serde::Serialize;
use serde::de::DeserializeOwned;
use sha2::{Digest, Sha256};
use tokio::sync::Semaphore;
use wasmtime::{
    Config, Engine, Instance, InstancePre, Linker, Module, Store, StoreLimits, StoreLimitsBuilder,
};
use wasmtime_wasi::WasiCtxBuilder;
use wasmtime_wasi::p1::{self, WasiP1Ctx};

use crate::abi::{
    ABI_VERSION, AbiRequest, EXPORT_ALLOC, EXPORT_CALL, EXPORT_VERSION, METHOD_MANIFEST, Manifest,
};
use crate::errors::{CODE_FAILED, CODE_MANIFEST_INVALID, CODE_MODULE_INVALID, PluginError};
use crate::exec::{invoke_guest_call, map_wasm_trap, spawn_epoch_ticker};
use crate::host_call::{register_host_call, validate_module_shape};
use crate::http::HttpGrant;
use crate::manifest::decode_manifest;
use crate::output::CallOutput;

pub const DEFAULT_MEMORY_LIMIT_BYTES: usize = 64 << 20;
pub const DEFAULT_CALL_TIMEOUT: Duration = Duration::from_secs(10);
pub const DEFAULT_MAX_MESSAGE_BYTES: usize = 1 << 20;
pub const DEFAULT_MAX_INSTANCES_PER_MODULE: usize = 4;
pub const DEFAULT_EPOCH_TICK: Duration = Duration::from_millis(25);
pub const DEFAULT_MAX_WASM_STACK: usize = 1 << 20;

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct RuntimeLimits {
    pub memory_bytes: usize,
    pub timeout: Duration,
    pub max_message_bytes: usize,
    pub max_instances_per_module: usize,
    pub epoch_tick: Duration,
    pub max_wasm_stack: usize,
}

impl Default for RuntimeLimits {
    fn default() -> Self {
        Self {
            memory_bytes: DEFAULT_MEMORY_LIMIT_BYTES,
            timeout: DEFAULT_CALL_TIMEOUT,
            max_message_bytes: DEFAULT_MAX_MESSAGE_BYTES,
            max_instances_per_module: DEFAULT_MAX_INSTANCES_PER_MODULE,
            epoch_tick: DEFAULT_EPOCH_TICK,
            max_wasm_stack: DEFAULT_MAX_WASM_STACK,
        }
    }
}

impl RuntimeLimits {
    fn epoch_ticks_for_timeout(self) -> u64 {
        let tick_ms = u64::try_from(self.epoch_tick.as_millis())
            .unwrap_or(1)
            .max(1);
        let timeout_ms = u64::try_from(self.timeout.as_millis()).unwrap_or(1).max(1);
        timeout_ms.div_ceil(tick_ms).max(1)
    }
}

#[derive(Clone, Default)]
pub struct CallOptions {
    pub method: String,
    pub secrets: Vec<String>,
    pub suppress_diagnostics: bool,
    pub http: Option<HttpGrant>,
}

pub trait LoadedPlugin: Send + Sync {
    fn digest(&self) -> &str;
    fn call_raw(
        &self,
        options: CallOptions,
        params: Option<serde_json::Value>,
    ) -> BoxFuture<'_, Result<serde_json::Value, PluginError>>;
    fn close(&self);
}

pub trait PluginRuntime: Send + Sync {
    fn load<'a>(
        &'a self,
        wasm_bytes: &'a [u8],
    ) -> BoxFuture<'a, Result<Arc<dyn LoadedPlugin>, PluginError>>;

    fn inspect<'a>(&'a self, wasm_bytes: &'a [u8]) -> BoxFuture<'a, Result<Manifest, PluginError>>;

    fn close(&self);
}

pub async fn call_typed<P, R>(
    plugin: &dyn LoadedPlugin,
    options: CallOptions,
    params: &P,
) -> Result<R, PluginError>
where
    P: Serialize + Sync,
    R: DeserializeOwned,
{
    let method = options.method.clone();
    let encoded_params = serde_json::to_value(params)
        .map_err(|err| PluginError::Runtime(format!("failed to encode params: {err}")))?;
    let raw = plugin.call_raw(options, Some(encoded_params)).await?;
    let raw_bytes = serde_json::to_vec(&raw)
        .map_err(|err| PluginError::Runtime(format!("failed to encode result: {err}")))?;
    olp_domain::oif::decode_strict(&raw_bytes).map_err(|_| {
        PluginError::refuse(
            CODE_FAILED,
            format!("The plugin's result does not match the {method} result."),
        )
    })
}

pub(crate) struct ActiveCall {
    pub(crate) output: Arc<CallOutput>,
    pub(crate) http: Option<HttpGrant>,
    pub(crate) max_message_bytes: usize,
}

pub(crate) struct StoreState {
    wasi: WasiP1Ctx,
    limits: StoreLimits,
    pub(crate) active: Option<ActiveCall>,
}

struct PooledInstance {
    store: Store<StoreState>,
    instance: Instance,
}

pub struct WasmtimeRuntime {
    engine: Engine,
    linker: Arc<Linker<StoreState>>,
    limits: RuntimeLimits,
    closed: Arc<AtomicBool>,
    ticker_stop: Arc<AtomicBool>,
}

impl Drop for WasmtimeRuntime {
    fn drop(&mut self) {
        self.ticker_stop.store(true, Ordering::Release);
    }
}

impl WasmtimeRuntime {
    pub fn new(limits: RuntimeLimits) -> Result<Self, PluginError> {
        let mut config = Config::new();
        config
            .epoch_interruption(true)
            .max_wasm_stack(limits.max_wasm_stack)
            .debug_info(false);
        let engine = Engine::new(&config)
            .map_err(|err| PluginError::Runtime(format!("wasmtime engine init failed: {err}")))?;

        let mut linker: Linker<StoreState> = Linker::new(&engine);
        p1::add_to_linker_async(&mut linker, |state: &mut StoreState| &mut state.wasi)
            .map_err(|err| PluginError::Runtime(format!("wasi linker init failed: {err}")))?;
        register_host_call(&mut linker)?;

        let ticker_stop = Arc::new(AtomicBool::new(false));
        spawn_epoch_ticker(engine.clone(), limits.epoch_tick, Arc::clone(&ticker_stop));

        Ok(Self {
            engine,
            linker: Arc::new(linker),
            limits,
            closed: Arc::new(AtomicBool::new(false)),
            ticker_stop,
        })
    }

    pub fn limits(&self) -> RuntimeLimits {
        self.limits
    }

    pub async fn load_module(&self, wasm_bytes: &[u8]) -> Result<Arc<WasmModule>, PluginError> {
        if self.closed.load(Ordering::Acquire) {
            return Err(PluginError::RuntimeClosed);
        }
        let digest = hex::encode(Sha256::digest(wasm_bytes));
        let compiled = Module::new(&self.engine, wasm_bytes).map_err(|_| {
            PluginError::refuse(
                CODE_MODULE_INVALID,
                "The file is not a valid WebAssembly module.",
            )
        })?;
        validate_module_shape(&compiled)?;
        let pre = self.linker.instantiate_pre(&compiled).map_err(|err| {
            PluginError::refuse(
                CODE_MODULE_INVALID,
                format!("The module cannot be linked: {err}"),
            )
        })?;

        let module = Arc::new(WasmModule {
            digest,
            engine: self.engine.clone(),
            pre,
            limits: self.limits,
            slots: Arc::new(Semaphore::new(self.limits.max_instances_per_module.max(1))),
            idle: Mutex::new(Vec::new()),
            closed: AtomicBool::new(false),
        });
        module.verify_abi_version().await?;
        Ok(module)
    }
}

impl PluginRuntime for WasmtimeRuntime {
    fn load<'a>(
        &'a self,
        wasm_bytes: &'a [u8],
    ) -> BoxFuture<'a, Result<Arc<dyn LoadedPlugin>, PluginError>> {
        Box::pin(async move {
            let module = self.load_module(wasm_bytes).await?;
            let loaded: Arc<dyn LoadedPlugin> = module;
            Ok(loaded)
        })
    }

    fn inspect<'a>(&'a self, wasm_bytes: &'a [u8]) -> BoxFuture<'a, Result<Manifest, PluginError>> {
        Box::pin(async move {
            let module = self.load_module(wasm_bytes).await?;
            let options = CallOptions {
                method: METHOD_MANIFEST.to_owned(),
                ..CallOptions::default()
            };
            let raw_res = module.call_raw(options, None).await;
            module.close();
            let raw = match raw_res {
                Ok(val) => val,
                Err(PluginError::Abi(abi_err)) => {
                    return Err(PluginError::refuse(
                        CODE_MANIFEST_INVALID,
                        format!("The plugin reported no manifest: {}", abi_err.message),
                    ));
                }
                Err(err) => return Err(err),
            };
            let bytes = serde_json::to_vec(&raw)
                .map_err(|err| PluginError::Runtime(format!("manifest json error: {err}")))?;
            decode_manifest(&bytes)
        })
    }

    fn close(&self) {
        self.closed.store(true, Ordering::Release);
        self.ticker_stop.store(true, Ordering::Release);
    }
}

pub struct WasmModule {
    digest: String,
    engine: Engine,
    pre: InstancePre<StoreState>,
    limits: RuntimeLimits,
    slots: Arc<Semaphore>,
    idle: Mutex<Vec<PooledInstance>>,
    closed: AtomicBool,
}

impl WasmModule {
    async fn verify_abi_version(&self) -> Result<(), PluginError> {
        let mut pooled = self.acquire_instance().await?;
        let output = Arc::new(CallOutput::new(&self.digest, EXPORT_VERSION, &[], false));
        let limits = self.limits;
        let res = self
            .run_with_timeout(&mut pooled, output, None, move |store, instance| {
                Box::pin(async move {
                    let func = instance
                        .get_typed_func::<(), i32>(&mut *store, EXPORT_VERSION)
                        .map_err(|_| {
                            PluginError::refuse(
                                CODE_MODULE_INVALID,
                                format!("The module does not export {EXPORT_VERSION}."),
                            )
                        })?;
                    let version = func
                        .call_async(&mut *store, ())
                        .await
                        .map_err(|err| map_wasm_trap(&err, limits))?;
                    if version != ABI_VERSION {
                        return Err(PluginError::unsupported_abi(version));
                    }
                    if instance.get_memory(&mut *store, "memory").is_none() {
                        return Err(PluginError::refuse(
                            CODE_MODULE_INVALID,
                            format!(
                                "The module does not implement plugin ABI {ABI_VERSION}: it needs its memory, {EXPORT_ALLOC} and {EXPORT_CALL} exported."
                            ),
                        ));
                    }
                    Ok(())
                })
            })
            .await;
        self.release_instance(pooled, res.is_ok());
        res
    }

    async fn acquire_instance(&self) -> Result<PooledInstance, PluginError> {
        if self.closed.load(Ordering::Acquire) {
            return Err(PluginError::RuntimeClosed);
        }
        let permit = tokio::time::timeout(self.limits.timeout, self.slots.acquire())
            .await
            .map_err(|_| PluginError::timed_out(self.limits.timeout))?
            .map_err(|_| PluginError::RuntimeClosed)?;
        permit.forget();

        if let Ok(mut idle) = self.idle.lock()
            && let Some(existing) = idle.pop()
        {
            return Ok(existing);
        }

        match self.instantiate_fresh().await {
            Ok(inst) => Ok(inst),
            Err(err) => {
                self.slots.add_permits(1);
                Err(err)
            }
        }
    }

    async fn instantiate_fresh(&self) -> Result<PooledInstance, PluginError> {
        let wasi = WasiCtxBuilder::new().build_p1();
        let store_limits = StoreLimitsBuilder::new()
            .memory_size(self.limits.memory_bytes)
            .memories(1)
            .instances(1)
            .tables(4)
            .build();
        let mut store = Store::new(
            &self.engine,
            StoreState {
                wasi,
                limits: store_limits,
                active: None,
            },
        );
        store.limiter(|state| &mut state.limits);
        store.epoch_deadline_trap();
        store.set_epoch_deadline(self.limits.epoch_ticks_for_timeout());

        let instance =
            tokio::time::timeout(self.limits.timeout, self.pre.instantiate_async(&mut store))
                .await
                .map_err(|_| PluginError::timed_out(self.limits.timeout))?
                .map_err(|err| map_wasm_trap(&err, self.limits))?;

        if let Ok(init_fn) = instance.get_typed_func::<(), ()>(&mut store, "_initialize") {
            tokio::time::timeout(self.limits.timeout, init_fn.call_async(&mut store, ()))
                .await
                .map_err(|_| PluginError::timed_out(self.limits.timeout))?
                .map_err(|err| map_wasm_trap(&err, self.limits))?;
        }
        Ok(PooledInstance { store, instance })
    }

    fn release_instance(&self, mut pooled: PooledInstance, reusable: bool) {
        pooled.store.data_mut().active = None;
        if reusable
            && !self.closed.load(Ordering::Acquire)
            && let Ok(mut idle) = self.idle.lock()
        {
            idle.push(pooled);
        }
        self.slots.add_permits(1);
    }

    async fn run_with_timeout<T, F>(
        &self,
        pooled: &mut PooledInstance,
        output: Arc<CallOutput>,
        http: Option<HttpGrant>,
        operation: F,
    ) -> Result<T, PluginError>
    where
        F: for<'a> FnOnce(
            &'a mut Store<StoreState>,
            Instance,
        ) -> BoxFuture<'a, Result<T, PluginError>>,
    {
        pooled.store.data_mut().active = Some(ActiveCall {
            output,
            http,
            max_message_bytes: self.limits.max_message_bytes,
        });
        pooled
            .store
            .set_epoch_deadline(self.limits.epoch_ticks_for_timeout());
        let inst = pooled.instance;
        let fut = operation(&mut pooled.store, inst);
        let result = tokio::time::timeout(self.limits.timeout, fut).await;
        pooled.store.data_mut().active = None;
        match result {
            Ok(inner) => inner,
            Err(_) => Err(PluginError::timed_out(self.limits.timeout)),
        }
    }
}

impl LoadedPlugin for WasmModule {
    fn digest(&self) -> &str {
        &self.digest
    }

    fn call_raw(
        &self,
        options: CallOptions,
        params: Option<serde_json::Value>,
    ) -> BoxFuture<'_, Result<serde_json::Value, PluginError>> {
        Box::pin(async move {
            let payload = serde_json::to_vec(&AbiRequest {
                method: options.method.clone(),
                params,
            })
            .map_err(|err| PluginError::Runtime(format!("request marshal failed: {err}")))?;
            if payload.len() > self.limits.max_message_bytes {
                return Err(PluginError::refuse(
                    CODE_FAILED,
                    "The request exceeds the 1 MiB message limit.",
                ));
            }
            let output = Arc::new(CallOutput::new(
                &self.digest,
                &options.method,
                &options.secrets,
                options.suppress_diagnostics,
            ));
            let max_msg = self.limits.max_message_bytes;
            let limits = self.limits;
            let mut pooled = self.acquire_instance().await?;
            let out_for_call = Arc::clone(&output);
            let res = self
                .run_with_timeout(
                    &mut pooled,
                    out_for_call,
                    options.http,
                    move |store, inst| {
                        Box::pin(async move {
                            invoke_guest_call(store, inst, &payload, max_msg, limits, &output).await
                        })
                    },
                )
                .await;
            let reusable = matches!(&res, Ok(_) | Err(PluginError::Abi(_)));
            self.release_instance(pooled, reusable);
            res
        })
    }

    fn close(&self) {
        self.closed.store(true, Ordering::Release);
        if let Ok(mut idle) = self.idle.lock() {
            idle.clear();
        }
    }
}
