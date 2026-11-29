package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/plugin/abi"
)

type limits struct {
	Memory    uint32
	Time      time.Duration
	Stack     uint32
	Instances int
}

var defaultLimits = limits{Memory: 64 << 20, Time: 10 * time.Second, Stack: 8 << 20, Instances: 4}

const (
	maxMessage = 1 << 20
	wasmPage   = 64 << 10
)

var (
	i32 = api.ValueTypeI32
	i64 = api.ValueTypeI64
)

type Engine int

const (
	Interpreted Engine = iota
	Compiled
)

type Runtime struct {
	engine wazero.Runtime
	log    *slog.Logger
	mu     sync.RWMutex
	closed bool
}

func NewRuntime(ctx context.Context, engine Engine, log *slog.Logger) (*Runtime, error) {
	config := wazero.NewRuntimeConfigInterpreter()
	if engine == Compiled {
		config = wazero.NewRuntimeConfig()
	}
	config = config.WithCoreFeatures(api.CoreFeaturesV2 &^ api.CoreFeatureReferenceTypes).
		WithDebugInfoEnabled(false).
		WithMemoryLimitPages(defaultLimits.Memory / wasmPage).
		WithCloseOnContextDone(true)
	r := &Runtime{engine: wazero.NewRuntimeWithConfig(ctx, config), log: log}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, r.engine); err != nil {
		_ = r.engine.Close(ctx)
		return nil, err
	}
	_, err := r.engine.NewHostModuleBuilder(abi.HostModule).
		NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(hostCall), []api.ValueType{i32, i32}, []api.ValueType{i64}).
		Export(abi.HostCall).
		Instantiate(ctx)
	if err != nil {
		_ = r.engine.Close(ctx)
		return nil, err
	}
	return r, nil
}

func (r *Runtime) Close(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return r.engine.Close(ctx)
}

var errClosedRuntime = errors.New("the plugin runtime is closed")

type Module struct {
	Digest   string
	runtime  *Runtime
	compiled wazero.CompiledModule
	slots    chan struct{}
	mu       sync.Mutex
	idle     []*instance
	closed   bool
}

type instance struct {
	module api.Module
	out    *output
}

func (r *Runtime) Load(ctx context.Context, module []byte) (*Module, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return nil, errClosedRuntime
	}
	sum := sha256.Sum256(module)
	declared, err := declare(module)
	if err != nil {
		return nil, err
	}
	compiled, err := r.engine.CompileModule(experimental.WithFunctionListenerFactory(ctx, frames(declared)), module)
	if err != nil {
		return nil, errNotModule
	}
	m := &Module{Digest: hex.EncodeToString(sum[:]), runtime: r, compiled: compiled, slots: make(chan struct{}, defaultLimits.Instances)}
	if err = m.checkABI(ctx); err != nil {
		_ = compiled.Close(ctx)
		return nil, err
	}
	return m, nil
}

func (m *Module) Close(ctx context.Context) error {
	m.mu.Lock()
	idle := m.idle
	m.idle, m.closed = nil, true
	m.mu.Unlock()
	for _, inst := range idle {
		_ = inst.module.Close(ctx)
	}
	return m.compiled.Close(ctx)
}

func (r *Runtime) Inspect(ctx context.Context, module []byte) (abi.Manifest, error) {
	m, err := r.Load(ctx, module)
	if err != nil {
		return abi.Manifest{}, err
	}
	defer func() { _ = m.Close(context.WithoutCancel(ctx)) }()
	var raw json.RawMessage
	if err := m.Call(ctx, Call{Method: abi.MethodManifest}, &raw); err != nil {
		if reported, ok := errors.AsType[*abi.Error](err); ok {
			return abi.Manifest{}, refuse(CodeManifestInvalid, "The plugin reported no manifest: "+reported.Message)
		}
		return abi.Manifest{}, err
	}
	return decodeManifest(raw)
}

func (m *Module) checkABI(ctx context.Context) error {
	exports := m.compiled.ExportedFunctions()
	if _, command := exports["_start"]; command {
		return refuse(CodeModuleInvalid, "The module is a WASI command. Build the plugin as a reactor, with -buildmode=c-shared.")
	}
	if !hasSignature(exports[abi.ExportVersion], nil, []api.ValueType{i32}) {
		return refuse(CodeModuleInvalid, "The module does not export "+abi.ExportVersion+", so it is not a plugin.")
	}
	for _, imported := range m.compiled.ImportedFunctions() {
		module, name, _ := imported.Import()
		switch {
		case module == wasi_snapshot_preview1.ModuleName:
		case module == abi.HostModule && name == abi.HostCall && hasSignature(imported, []api.ValueType{i32, i32}, []api.ValueType{i64}):
		case module == abi.HostModule:
			return refuse(CodeABIUnsupported, fmt.Sprintf("The module imports %s.%s, which plugin ABI %d does not provide. It was built for another ABI version.", module, name, abi.Version))
		default:
			return refuse(CodeModuleInvalid, fmt.Sprintf("The module imports %s.%s, which OLP does not provide.", module, name))
		}
	}
	return m.run(ctx, Call{Method: abi.ExportVersion}, func(ctx context.Context, inst api.Module, _ *output) error {
		results, err := inst.ExportedFunction(abi.ExportVersion).Call(ctx)
		if err != nil {
			return err
		}
		if version := int32(results[0]); version != abi.Version {
			return refuse(CodeABIUnsupported, fmt.Sprintf("The module was built for plugin ABI %d; this OLP runs ABI %d.", version, abi.Version))
		}
		if !hasSignature(exports[abi.ExportAlloc], []api.ValueType{i32}, []api.ValueType{i32}) ||
			!hasSignature(exports[abi.ExportCall], []api.ValueType{i32, i32}, []api.ValueType{i64}) ||
			inst.Memory() == nil {
			return refuse(CodeModuleInvalid, fmt.Sprintf("The module does not implement plugin ABI %d: it needs its memory, %s and %s exported.", abi.Version, abi.ExportAlloc, abi.ExportCall))
		}
		return nil
	})
}

func hasSignature(f api.FunctionDefinition, params, results []api.ValueType) bool {
	return f != nil && bytes.Equal(f.ParamTypes(), params) && bytes.Equal(f.ResultTypes(), results)
}

type Call struct {
	SuppressDiagnostics bool
	Method              string
	Params              any
	Secrets             []string
	HTTP                *HTTP
	out                 *output
}

func (c Call) output(log *slog.Logger, digest string) *output {
	if c.out != nil {
		return c.out
	}
	out := newOutput(log.With("plugin_digest", digest, "plugin_method", c.Method), c.Secrets)
	if c.SuppressDiagnostics {
		out.suppressed = true
		out.budget = 0
	}
	return out
}

func (m *Module) Call(ctx context.Context, call Call, result any) error {
	message, err := call.request()
	if err != nil {
		return err
	}
	request, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return m.run(ctx, call, func(ctx context.Context, inst api.Module, out *output) error {
		ptr, err := lend(ctx, inst, request)
		if err != nil {
			return err
		}
		results, err := inst.ExportedFunction(abi.ExportCall).Call(ctx, uint64(ptr), uint64(len(request)))
		if err != nil {
			return err
		}
		data, err := borrow(inst, results[0])
		if err != nil {
			return err
		}
		var response abi.Response
		if err = json.Unmarshal(data, &response); err != nil {
			return refuse(CodeFailed, "The plugin answered with something other than a JSON response.")
		}
		return decodeResult(out, call.Method, response, result)
	})
}

func (c Call) context(ctx context.Context, out *output) context.Context {
	ctx = context.WithValue(ctx, outputKey{}, out)
	return context.WithValue(ctx, httpKey{}, c.HTTP)
}

func (c Call) request() (abi.Request, error) {
	params, err := json.Marshal(c.Params)
	return abi.Request{Method: c.Method, Params: params}, err
}

func decodeResult(out *output, method string, response abi.Response, result any) error {
	if response.Error != nil {
		return &abi.Error{Code: out.redact(response.Error.Code), Message: out.redact(response.Error.Message)}
	}
	if result == nil {
		return nil
	}
	if err := oif.DecodeStrict(response.Result, result); err != nil {
		return refuse(CodeFailed, "The plugin's result does not match the "+method+" result.")
	}
	return nil
}

func (m *Module) run(ctx context.Context, call Call, use func(context.Context, api.Module, *output) error) error {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, defaultLimits.Time)
	defer cancel()
	out := call.output(m.runtime.log, m.Digest)
	defer out.close()
	ctx = call.context(ctx, out)
	ctx = context.WithValue(ctx, stackKey{}, &stack{limit: uint64(defaultLimits.Stack) / 8})
	inst, err := m.acquire(ctx, out)
	if err == nil {
		err = use(ctx, inst.module, out)
		_, reported := errors.AsType[*abi.Error](err)
		m.release(inst, err == nil || reported)
	}
	if err == nil || isReported(err) {
		return err
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return refuseTimedOut(defaultLimits.Time)
	case errors.Is(err, errStackExhausted):
		return refuse(CodeFailed, fmt.Sprintf("The plugin exhausted its %d KiB stack limit.", defaultLimits.Stack>>10))
	}
	return refuse(CodeFailed, "The plugin stopped: it trapped, exited or exhausted its memory limit.")
}

func (m *Module) acquire(ctx context.Context, out *output) (*instance, error) {
	select {
	case m.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	m.mu.Lock()
	var taken *instance
	if n := len(m.idle); n > 0 {
		taken, m.idle = m.idle[n-1], m.idle[:n-1]
	}
	m.mu.Unlock()
	if taken != nil {
		taken.out = out
		return taken, nil
	}
	made := &instance{out: out}
	config := wazero.NewModuleConfig().
		WithName("").
		WithStartFunctions("_initialize").
		WithSysWalltime().
		WithSysNanotime().
		WithRandSource(rand.Reader).
		WithStdout(console{made, "stdout"}).
		WithStderr(console{made, "stderr"})
	module, err := m.runtime.engine.InstantiateModule(ctx, m.compiled, config)
	if err != nil {
		<-m.slots
		return nil, err
	}
	made.module = module
	return made, nil
}

func (m *Module) release(taken *instance, reusable bool) {
	taken.out = nil
	m.mu.Lock()
	if reusable && !m.closed {
		m.idle = append(m.idle, taken)
		taken = nil
	}
	m.mu.Unlock()
	if taken != nil {
		_ = taken.module.Close(context.Background())
	}
	<-m.slots
}

type console struct {
	instance *instance
	name     string
}

func (c console) Write(p []byte) (int, error) {
	if out := c.instance.out; out != nil {
		return out.stream(c.name).Write(p)
	}
	return len(p), nil
}

func isReported(err error) bool {
	_, refused := errors.AsType[*problem.Problem](err)
	_, reported := errors.AsType[*abi.Error](err)
	return refused || reported
}

func hostCall(ctx context.Context, inst api.Module, stack []uint64) {
	var response abi.Response
	message, ok := inst.Memory().Read(uint32(stack[0]), uint32(stack[1]))
	var request abi.Request
	switch {
	case !ok:
		panic(refuse(CodeFailed, "The plugin passed OLP a buffer outside its memory."))
	case len(message) > maxMessage || json.Unmarshal(message, &request) != nil:
		response.Error = &abi.Error{Code: abi.CodeInvalidRequest, Message: "Capability requests are JSON calls of at most 1 MiB."}
	default:
		response = capability(ctx, request)
	}
	data, _ := json.Marshal(response)
	ptr, err := lend(ctx, inst, data)
	if err != nil {
		panic(err)
	}
	stack[0] = abi.Pack(ptr, uint32(len(data)))
}

func capability(ctx context.Context, request abi.Request) abi.Response {
	var response abi.Response
	switch request.Method {
	case abi.CapabilityLog:
		var record abi.LogRecord
		if json.Unmarshal(request.Params, &record) != nil {
			response.Error = &abi.Error{Code: abi.CodeInvalidRequest, Message: "A log request carries a log record."}
			break
		}
		out, granted := ctx.Value(outputKey{}).(*output)
		if !granted {
			response.Error = noCapability(request.Method)
			break
		}
		out.record(record)
	case abi.CapabilityHTTP:
		response.Result, response.Error = serveHTTP(ctx, request.Params)
	default:
		response.Error = noCapability(request.Method)
	}
	return response
}

func noCapability(name string) *abi.Error {
	return &abi.Error{Code: abi.CodeUnknownMethod, Message: "OLP grants this call no capability named " + name + "."}
}

func lend(ctx context.Context, inst api.Module, message []byte) (uint32, error) {
	results, err := inst.ExportedFunction(abi.ExportAlloc).Call(ctx, uint64(len(message)))
	if err != nil {
		return 0, err
	}
	ptr := uint32(results[0])
	if !inst.Memory().Write(ptr, message) {
		return 0, refuse(CodeFailed, "The plugin allocated a buffer outside its memory.")
	}
	return ptr, nil
}

func borrow(inst api.Module, packed uint64) ([]byte, error) {
	ptr, size := abi.Unpack(packed)
	if size > maxMessage {
		return nil, refuse(CodeFailed, "The plugin's response exceeds 1 MiB.")
	}
	data, ok := inst.Memory().Read(ptr, size)
	if !ok {
		return nil, refuse(CodeFailed, "The plugin returned a buffer outside its memory.")
	}
	return bytes.Clone(data), nil
}
