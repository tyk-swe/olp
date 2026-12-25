package external

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/guardrails/vendor"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

// ValidateCredential accepts the sealed JSON credentials supported by the
// guardrail evaluator and its network connection.
func ValidateCredential(secret []byte) error {
	var c externalCredential
	if len(secret) > 0 && len(secret) <= 256<<10 && guardrails.DecodeConfig(secret, &c) == nil && (c.APIKey != "" || len(c.SigningKey) >= 32 || (c.AccessKeyID != "" && c.SecretAccessKey != "") || (c.ClientID != "" && c.ClientSecret != "")) {
		return nil
	}
	if len(secret) > 0 && len(secret) <= 256<<10 && egress.ValidateConnectionSecret(secret) == nil {
		return nil
	}
	return errors.New("supply a bounded guardrail credential object")
}

const (
	// DefaultSegmentConcurrency is the default maximum number of concurrent
	// vendor segment calls per evaluation.
	DefaultSegmentConcurrency = 8
	// MaxSegmentConcurrency caps per-evaluation vendor segment concurrency so
	// one evaluation cannot exhaust transport connections.
	MaxSegmentConcurrency = 32
)

// Runner shares transport pools, but breakers belong to one immutable
// guardrail revision.
type Runner struct {
	Egress             egress.Policy
	Clients            *egress.ConnectionClientCache
	SegmentConcurrency int
	mu                 sync.Mutex
	breakers           map[string]*circuit
}

func normalizeSegmentConcurrency(limit int) int {
	if limit <= 0 {
		return DefaultSegmentConcurrency
	}
	return min(limit, MaxSegmentConcurrency)
}

func (r *Runner) segmentConcurrency() int {
	return normalizeSegmentConcurrency(r.SegmentConcurrency)
}

func (r *Runner) For(c guardrails.Caller) guardrails.Evaluator {
	return guardrails.EvaluatorFunc(func(ctx context.Context, d guardrails.Revision, spec guardrails.Spec, e guardrails.Evaluation) (guardrails.Verdict, error) {
		return r.evaluate(ctx, c, d, spec, e)
	})
}

type circuit struct {
	failures int
	until    time.Time
	probe    bool
}
type externalCredential struct {
	vendor.Credential
	SigningKey string `json:"signing_key"`
}

func (r *Runner) enter(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.breakers == nil {
		r.breakers = map[string]*circuit{}
	}
	c := r.breakers[id]
	if c == nil {
		if len(r.breakers) >= 10000 {
			return false
		}
		r.breakers[id] = &circuit{}
		return true
	}
	if c.failures < 5 {
		return true
	}
	if time.Now().Before(c.until) || c.probe {
		return false
	}
	c.probe = true
	return true
}
func (r *Runner) leave(id string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.breakers[id]
	c.probe = false
	if err == nil {
		c.failures = 0
		c.until = time.Time{}
	} else {
		c.failures++
		if c.failures >= 5 {
			c.until = time.Now().Add(30 * time.Second)
		}
	}
}
func (r *Runner) evaluate(ctx context.Context, c guardrails.Caller, d guardrails.Revision, spec guardrails.Spec, e guardrails.Evaluation) (verdict guardrails.Verdict, err error) {
	if d.TimeoutMS < 1 || d.TimeoutMS > 300000 || guardrails.ValidateSegments(e.Segments) != nil || !e.Phase.Valid() {
		return verdict, guardrails.ErrEvaluation
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(d.TimeoutMS)*time.Millisecond)
	defer cancel()
	if !r.enter(d.ID) {
		return verdict, guardrails.ErrEvaluation
	}
	defer func() {
		if err == nil {
			err = guardrails.ValidateVerdict(verdict, e.Segments)
		}
		r.leave(d.ID, err)
		if err != nil {
			err = guardrails.ErrEvaluation
		}
	}()
	return r.dispatch(ctx, c, d, spec, e)
}

func (r *Runner) dispatch(ctx context.Context, c guardrails.Caller, d guardrails.Revision, spec guardrails.Spec, e guardrails.Evaluation) (guardrails.Verdict, error) {
	switch s := spec.(type) {
	case guardrails.ModelSpec:
		if c.Model == nil {
			return guardrails.Verdict{}, guardrails.ErrEvaluation
		}
		return c.Model(ctx, d, s, e)
	case guardrails.PluginSpec:
		if c.Plugin == nil {
			return guardrails.Verdict{}, guardrails.ErrEvaluation
		}
		return c.Plugin(ctx, d, s, e)
	case guardrails.WebhookSpec:
		client, credential, err := r.connect(ctx, c, d, s.Connection, s.Endpoint)
		if err != nil {
			return guardrails.Verdict{}, err
		}
		return webhook(ctx, client, s.Endpoint, credential.SigningKey, d, e)
	case guardrails.VendorSpec:
		client, credential, err := r.connect(ctx, c, d, s.Connection, s.Endpoints()...)
		if err != nil {
			return guardrails.Verdict{}, err
		}
		return vendorVerdict(ctx, s.Spec, client, credential.Credential, e, r.segmentConcurrency())
	default:
		return guardrails.Verdict{}, guardrails.ErrEvaluation
	}
}

func (r *Runner) connect(ctx context.Context, caller guardrails.Caller, d guardrails.Revision, c vendor.Connection, endpoints ...string) (*http.Client, externalCredential, error) {
	for _, endpoint := range endpoints {
		if _, err := r.Egress.ValidateEndpoint(endpoint); err != nil {
			return nil, externalCredential{}, err
		}
	}
	if err := r.Egress.ValidateConnection(c.Network); err != nil {
		return nil, externalCredential{}, err
	}
	if caller.Credential == nil || r.Clients == nil {
		return nil, externalCredential{}, guardrails.ErrEvaluation
	}
	secret, err := caller.Credential(ctx, c.CredentialRef)
	if err != nil {
		return nil, externalCredential{}, err
	}
	var credential externalCredential
	if err := json.Unmarshal(secret, &credential); err != nil {
		return nil, externalCredential{}, err
	}
	network, err := networkSecret(ctx, caller, c.Network)
	if err != nil {
		return nil, externalCredential{}, err
	}
	client, err := r.Clients.ClientScoped("guardrail/"+d.GuardrailID+"/"+d.ID, r.Egress, c.Network, network, time.Duration(d.TimeoutMS)*time.Millisecond)
	return client, credential, err
}

func networkSecret(ctx context.Context, caller guardrails.Caller, network *egress.ConnectionOptions) ([]byte, error) {
	if network == nil || network.CredentialID == "" {
		return nil, nil
	}
	return caller.Credential(ctx, network.CredentialID)
}

func webhook(ctx context.Context, client *http.Client, endpoint, key string, d guardrails.Revision, e guardrails.Evaluation) (guardrails.Verdict, error) {
	if len(key) < 32 {
		return guardrails.Verdict{}, guardrails.ErrEvaluation
	}
	body := map[string]any{"guardrail": d.Name, "phase": e.Phase, "request_id": e.RequestID, "route": e.Route, "segments": e.Segments}
	raw, err := vendor.PostJSON(ctx, Client{client}, endpoint, body, func(req *http.Request, encoded []byte) error {
		req.Header.Set("X-OLP-Signature", Signature([]byte(key), time.Now(), encoded))
		return nil
	})
	if err != nil {
		return guardrails.Verdict{}, err
	}
	var verdict guardrails.WireVerdict
	if err := guardrails.DecodeConfig(raw, &verdict); err != nil {
		return guardrails.Verdict{}, err
	}
	return verdict.Verdict()
}

type finding struct {
	segment  string
	decision vendor.Decision
}

func vendorVerdict(ctx context.Context, spec vendor.Spec, client *http.Client, credential vendor.Credential, e guardrails.Evaluation, limit int) (guardrails.Verdict, error) {
	if len(e.Segments) == 0 {
		return guardrails.Verdict{}, nil
	}
	workers := min(normalizeSegmentConcurrency(limit), len(e.Segments))
	transport := Client{client}
	if workers == 1 {
		var findings []finding
		for _, s := range e.Segments {
			decision, err := spec.Call(ctx, transport, credential, vendorRequest(e.Phase, s))
			if err != nil {
				return guardrails.Verdict{}, err
			}
			if decision.Flagged() {
				findings = append(findings, finding{segment: s.ID, decision: decision})
			}
		}
		return buildVendorVerdict(findings)
	}

	decisions := make([]vendor.Decision, len(e.Segments))
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		nextIdx  atomic.Int64
		errOnce  sync.Once
		firstErr error
		wg       sync.WaitGroup
	)
	for range workers {
		wg.Go(func() {
			for {
				if callCtx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(e.Segments) {
					return
				}
				decision, err := spec.Call(callCtx, transport, credential, vendorRequest(e.Phase, e.Segments[idx]))
				if err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
				decisions[idx] = decision
			}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return guardrails.Verdict{}, firstErr
	}
	if err := ctx.Err(); err != nil {
		return guardrails.Verdict{}, err
	}

	var findings []finding
	for i, decision := range decisions {
		if decision.Flagged() {
			findings = append(findings, finding{segment: e.Segments[i].ID, decision: decision})
		}
	}
	return buildVendorVerdict(findings)
}

func buildVendorVerdict(findings []finding) (guardrails.Verdict, error) {
	if len(findings) == 0 {
		return guardrails.Verdict{}, nil
	}
	return (guardrails.WireVerdict{Action: string(guardrail.Block), Categories: findingCategories(findings), Redactions: completeRepairs(findings)}).Verdict()
}

func vendorRequest(phase guardrail.Phase, s guardrails.Segment) vendor.Request {
	return vendor.Request{Output: guardrail.OutputPhase(phase), Document: s.Kind == guardrails.ToolResult, Role: vendorRole(phase, s.Role), Text: s.Text}
}

func vendorRole(phase guardrail.Phase, role guardrails.Role) vendor.Role {
	switch {
	case guardrail.OutputPhase(phase) || role == guardrails.Assistant:
		return vendor.Assistant
	case role == guardrails.System || role == guardrails.Developer:
		return vendor.System
	default:
		return vendor.User
	}
}

func findingCategories(findings []finding) []string {
	var categories []string
	for _, f := range findings {
		for _, category := range f.decision.Categories() {
			if !slices.Contains(categories, category) {
				categories = append(categories, category)
			}
		}
	}
	return categories
}

func completeRepairs(findings []finding) []guardrails.Redaction {
	var redactions []guardrails.Redaction
	for _, f := range findings {
		spans := f.decision.Spans()
		if len(spans) == 0 {
			return nil
		}
		for _, span := range spans {
			redactions = append(redactions, guardrails.Redaction{Segment: f.segment, Start: span.Start, End: span.End, Replacement: span.Replacement})
		}
	}
	return guardrails.MergeRedactions(redactions)
}

// Signature authenticates a timestamp and the exact transmitted bytes. Receivers
// should reject timestamps outside their replay window and compare MACs in
// constant time.
func Signature(key []byte, now time.Time, body []byte) string {
	timestamp := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "t=" + timestamp + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}
