package resources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func TestLocalIDAndParseLocalID(t *testing.T) {
	t.Parallel()

	id := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789abc")
	kinds := append([]string{
		KindFile, KindBatch, KindResponse, KindContinuation, KindStrictResponse, KindInteraction,
		KindStrictFile, KindStrictBatch, KindAnthropicFile, KindAnthropicBatch, KindGeminiUpload,
		KindGeminiFile, KindGeminiBatch, KindCloudBatch,
	}, retained.Kinds()...)

	for _, kind := range kinds {
		local := LocalID(kind, id)
		gotKind, gotID, err := ParseLocalID(local)
		if err != nil {
			t.Fatalf("ParseLocalID(%q) unexpected error: %v", local, err)
		}
		if gotKind != kind || gotID != id {
			t.Fatalf("ParseLocalID(%q) = (%q, %v), want (%q, %v)", local, gotKind, gotID, kind, id)
		}
	}

	malformed := []string{
		"",
		"file",
		"_0195b6e84f207c10a91b123456789abc",
		"unknown_0195b6e84f207c10a91b123456789abc",
		"file_0195b6e84f207c10a91b123456789ab",
		"file_0195b6e84f207c10a91b123456789abcd",
		"file_0195b6e8-4f20-7c10-a91b-123456789abc",
		"file_0195B6E84F207C10A91B123456789ABC",
		"file_0195b6e84f207c10a91b123456789abg",
		"file_00000000000000000000000000000000",
		"file_0195b6e84f207c10a91b123456789abc ",
	}
	for _, raw := range malformed {
		gotKind, gotID, err := ParseLocalID(raw)
		if !errors.Is(err, ErrNotFound) || gotKind != "" || gotID != uuid.Nil {
			t.Errorf("ParseLocalID(%q) = (%q, %v, %v), want (\"\", Nil, ErrNotFound)", raw, gotKind, gotID, err)
		}
	}
}

func TestListCursorLocalUUID(t *testing.T) {
	t.Parallel()

	id := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789abc")

	got, err := (ListCursor{}).localUUID([]string{KindFile})
	if err != nil || got != uuid.Nil {
		t.Fatalf("empty cursor = (%v, %v), want (Nil, nil)", got, err)
	}

	got, err = (ListCursor{ID: LocalID(KindStrictFile, id)}).localUUID([]string{KindFile, KindStrictFile})
	if err != nil || got != id {
		t.Fatalf("matching kind cursor = (%v, %v), want (%v, nil)", got, err, id)
	}

	for _, tc := range []struct {
		name  string
		id    string
		kinds []string
	}{
		{name: "kind mismatch", id: LocalID(KindBatch, id), kinds: []string{KindFile, KindStrictFile}},
		{name: "empty kinds", id: LocalID(KindFile, id), kinds: nil},
		{name: "malformed id", id: "file_notauuid", kinds: []string{KindFile}},
	} {
		got, err := (ListCursor{ID: tc.id}).localUUID(tc.kinds)
		if !errors.Is(err, ErrNotFound) || got != uuid.Nil {
			t.Errorf("%s: localUUID = (%v, %v), want (Nil, ErrNotFound)", tc.name, got, err)
		}
	}
}

func TestSubmissionIDAndValidateSubmission(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	id := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789abc")

	validTimes := []time.Time{
		now,
		now.Add(-15 * time.Minute),
		now.Add(5 * time.Minute),
	}
	for _, at := range validTimes {
		sub := SubmissionID(at, id)
		if err := ValidateSubmission(sub, now); err != nil {
			t.Errorf("ValidateSubmission(%q) at %v = %v, want nil", sub, at, err)
		}
	}

	invalid := []string{
		SubmissionID(now.Add(-15*time.Minute-time.Millisecond), id),
		SubmissionID(now.Add(5*time.Minute+time.Millisecond), id),
		SubmissionID(now, uuid.Nil),
		"",
		"notadot",
		"abc." + id.String(),
		"+" + SubmissionID(now, id),
		"0" + SubmissionID(now, id),
		strings.ToUpper(SubmissionID(now, id)),
		SubmissionID(now, id) + ".extra",
	}
	for _, sub := range invalid {
		if err := ValidateSubmission(sub, now); !errors.Is(err, ErrSubmission) {
			t.Errorf("ValidateSubmission(%q) = %v, want ErrSubmission", sub, err)
		}
	}
}

func TestValidateContract(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	version := "v1"
	validExpires := now.Add(time.Hour)
	base := func() *Resource {
		v := version
		exp := validExpires
		return &Resource{
			Kind:            KindContinuation,
			ContractVersion: &v,
			ExpiresAt:       &exp,
			Metadata:        json.RawMessage(`{}`),
		}
	}

	unencrypted := NewContractStore(nil, "install-1", nil)
	if err := unencrypted.validateContract(base(), []byte("x")); !errors.Is(err, ErrContract) {
		t.Fatalf("unencrypted store validateContract = %v, want ErrContract", err)
	}
	var nilStore *ContractStore
	if nilStore.Encrypted() {
		t.Fatalf("nil ContractStore.Encrypted() = true, want false")
	}
	if NewContractStore(nil, "", &secrets.KeyRing{}).Encrypted() {
		t.Fatalf("empty installation Encrypted() = true, want false")
	}
	if !NewContractStore(nil, "install-1", &secrets.KeyRing{}).Encrypted() {
		t.Fatalf("configured encrypted store Encrypted() = false, want true")
	}

	cases := []struct {
		name      string
		encrypted bool
		build     func() (*Resource, []byte)
		want      error
	}{
		{
			name:      "valid continuation",
			encrypted: true,
			build:     func() (*Resource, []byte) { return base(), []byte("payload") },
		},
		{
			name:      "valid strict response at exact bounds",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base()
				r.Kind = KindStrictResponse
				v := strings.Repeat("a", 128)
				exp := now.Add(ContinuationLifetime)
				r.ContractVersion = &v
				r.ExpiresAt = &exp
				r.Metadata = bytes.Repeat([]byte("m"), metadataLimit)
				return r, bytes.Repeat([]byte("p"), MaxContinuationBytes)
			},
		},
		{
			name:      "unencrypted",
			encrypted: false,
			build:     func() (*Resource, []byte) { return base(), []byte("payload") },
			want:      ErrContract,
		},
		{
			name:      "nil resource",
			encrypted: true,
			build:     func() (*Resource, []byte) { return nil, []byte("payload") },
			want:      ErrContract,
		},
		{
			name:      "wrong kind",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base()
				r.Kind = KindStrictFile
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "empty contract version",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base()
				empty := ""
				r.ContractVersion = &empty
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "contract version over 128 bytes",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base()
				long := strings.Repeat("a", 129)
				r.ContractVersion = &long
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "empty payload",
			encrypted: true,
			build:     func() (*Resource, []byte) { return base(), nil },
			want:      ErrPayloadTooLarge,
		},
		{
			name:      "payload over limit",
			encrypted: true,
			build:     func() (*Resource, []byte) { return base(), make([]byte, MaxContinuationBytes+1) },
			want:      ErrPayloadTooLarge,
		},
		{
			name:      "expires at now",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base()
				exp := now
				r.ExpiresAt = &exp
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "expires beyond lifetime",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base()
				exp := now.Add(ContinuationLifetime + time.Second)
				r.ExpiresAt = &exp
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "metadata over limit",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base()
				r.Metadata = make([]byte, metadataLimit+1)
				return r, []byte("payload")
			},
			want: ErrMetadataTooLarge,
		},
	}
	for _, tc := range cases {
		r, payload := tc.build()
		err := validateContractAt(tc.encrypted, r, payload, now)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: validateContractAt = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestValidateDurable(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	base := func(kind string) *Resource {
		v := DurableContractVersion
		exp := now.Add(24 * time.Hour)
		return &Resource{
			Kind:            kind,
			ContractVersion: &v,
			ExpiresAt:       &exp,
			Metadata:        json.RawMessage(`{}`),
		}
	}

	if err := NewContractStore(nil, "install-1", nil).validateDurable(base(KindStrictFile), []byte("x")); !errors.Is(err, ErrContract) {
		t.Fatalf("unencrypted validateDurable = %v, want ErrContract", err)
	}

	cases := []struct {
		name      string
		encrypted bool
		build     func() (*Resource, []byte)
		want      error
	}{
		{
			name:      "valid strict file",
			encrypted: true,
			build:     func() (*Resource, []byte) { return base(KindStrictFile), []byte("payload") },
		},
		{
			name:      "valid strict batch at exact lifetime",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base(KindStrictBatch)
				exp := now.Add(DurableLifetime)
				r.ExpiresAt = &exp
				return r, []byte("payload")
			},
		},
		{
			name:      "wrong kind",
			encrypted: true,
			build:     func() (*Resource, []byte) { return base(KindFile), []byte("payload") },
			want:      ErrContract,
		},
		{
			name:      "wrong version",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base(KindStrictFile)
				other := "v2"
				r.ContractVersion = &other
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "submission id forbidden",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base(KindStrictFile)
				sub := "sub-1"
				r.SubmissionID = &sub
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "expires beyond durable lifetime",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base(KindStrictBatch)
				exp := now.Add(DurableLifetime + time.Second)
				r.ExpiresAt = &exp
				return r, []byte("payload")
			},
			want: ErrContract,
		},
		{
			name:      "empty payload",
			encrypted: true,
			build:     func() (*Resource, []byte) { return base(KindStrictFile), nil },
			want:      ErrPayloadTooLarge,
		},
		{
			name:      "metadata over limit",
			encrypted: true,
			build: func() (*Resource, []byte) {
				r := base(KindStrictFile)
				r.Metadata = make([]byte, metadataLimit+1)
				return r, []byte("payload")
			},
			want: ErrMetadataTooLarge,
		},
	}
	for _, tc := range cases {
		r, payload := tc.build()
		err := validateDurableAt(tc.encrypted, r, payload, now)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: validateDurableAt = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestRecoverBatchContract(t *testing.T) {
	t.Parallel()

	effective, err := json.Marshal(map[string]string{"input_file_id": "file-upstream-1", "endpoint": "/v1/responses"})
	if err != nil {
		t.Fatal(err)
	}
	staged, err := json.Marshal(map[string]any{
		"version":   DurableContractVersion,
		"effective": effective,
		"binding":   "model-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"id":"batch_1","status":"in_progress"}`)

	merged, err := recoverBatchContract(staged, "file-upstream-1", body)
	if err != nil {
		t.Fatalf("recoverBatchContract valid: %v", err)
	}
	var doc struct {
		Version string `json:"version"`
		Binding string `json:"binding"`
		Result  []byte `json:"result"`
	}
	if err := json.Unmarshal(merged, &doc); err != nil {
		t.Fatalf("unmarshal merged contract: %v", err)
	}
	if doc.Version != DurableContractVersion || doc.Binding != "model-a" || !bytes.Equal(doc.Result, body) {
		t.Fatalf("merged contract = %+v, want version=%q binding=%q result=%q", doc, DurableContractVersion, "model-a", body)
	}

	if _, err := recoverBatchContract(staged, "file-other", body); !errors.Is(err, ErrContract) {
		t.Errorf("mismatched input_file_id = %v, want ErrContract", err)
	}
	if _, err := recoverBatchContract([]byte(`not json`), "file-upstream-1", body); err == nil {
		t.Errorf("invalid staged JSON succeeded, want error")
	}
	if _, err := recoverBatchContract([]byte(`{"effective":123}`), "file-upstream-1", body); err == nil {
		t.Errorf("non-bytes effective field succeeded, want error")
	}
	badEffective, err := json.Marshal(map[string]any{"effective": []byte("{bad")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recoverBatchContract(badEffective, "file-upstream-1", body); !errors.Is(err, ErrContract) {
		t.Errorf("malformed effective JSON = %v, want ErrContract", err)
	}
}

func TestInteractionState(t *testing.T) {
	t.Parallel()

	for _, status := range []string{"created", StateDeleted, "pending", "queued", "in_progress", "completed", "failed", "cancelled"} {
		if !interactionState(status) {
			t.Errorf("interactionState(%q) = false, want true", status)
		}
	}
	for _, status := range []string{"", "unknown", "CREATED", "running"} {
		if interactionState(status) {
			t.Errorf("interactionState(%q) = true, want false", status)
		}
	}
}

func TestGeminiResultScope(t *testing.T) {
	t.Parallel()

	credA := "cred-a"
	credB := "cred-b"
	base := &Resource{
		APIKeyID:   "key-1",
		ProviderID: "prov-1",
		SlotID:     "slot-1",
	}
	output := *base
	output.UpstreamID = "files/abc#output"
	errView := *base
	errView.UpstreamID = "files/abc#error"

	scopeNil := geminiResultScope(&output, "files/abc")
	if scopeNil != geminiResultScope(&errView, "files/abc") {
		t.Fatalf("sibling views produced different scopes: %q vs %q", scopeNil, geminiResultScope(&errView, "files/abc"))
	}

	withCredA := *base
	withCredA.CredentialID = &credA
	withCredB := *base
	withCredB.CredentialID = &credB

	scopeA := geminiResultScope(&withCredA, "files/abc")
	scopeB := geminiResultScope(&withCredB, "files/abc")
	scopeOtherFile := geminiResultScope(&withCredA, "files/def")
	if scopeNil == scopeA || scopeA == scopeB || scopeA == scopeOtherFile {
		t.Fatalf("distinct scopes collided: nil=%q credA=%q credB=%q otherFile=%q", scopeNil, scopeA, scopeB, scopeOtherFile)
	}
}

func TestExpiryFailures(t *testing.T) {
	t.Parallel()

	first := errors.New("first accounting refusal")
	second := errors.New("second accounting refusal")

	var failures ExpiryFailures
	failures.record(first)
	failures.record(second)

	if failures.Count != 2 {
		t.Fatalf("Count = %d, want 2", failures.Count)
	}
	if !errors.Is(&failures, first) {
		t.Fatalf("Unwrap did not match first error: %v", failures.Unwrap())
	}
	if errors.Is(&failures, second) {
		t.Fatalf("Unwrap unexpectedly matched second error")
	}
	if got := failures.Error(); got != "2 resource expiry owners refused accounting" {
		t.Fatalf("Error() = %q", got)
	}
}

type fakeBatchSender struct {
	results *fakeBatchResults
}

func (f *fakeBatchSender) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return f.results
}

type fakeBatchResults struct {
	pgx.BatchResults
	rows       []pgx.Row
	index      int
	closeErr   error
	closeCalls int
}

func (f *fakeBatchResults) QueryRow() pgx.Row {
	row := f.rows[f.index]
	f.index++
	return row
}

func (f *fakeBatchResults) Close() error {
	f.closeCalls++
	return f.closeErr
}

type fakeResourceRow struct {
	resource Resource
	err      error
	panicMsg string
}

func (f fakeResourceRow) Scan(dest ...any) error {
	if f.panicMsg != "" {
		panic(f.panicMsg)
	}
	if f.err != nil {
		return f.err
	}
	*(dest[0].(*uuid.UUID)) = f.resource.UUID
	*(dest[1].(*string)) = f.resource.Kind
	*(dest[2].(*string)) = f.resource.APIKeyID
	*(dest[3].(*string)) = f.resource.RouteSlug
	*(dest[4].(*string)) = f.resource.ProviderID
	*(dest[5].(*string)) = f.resource.ProviderRevisionID
	*(dest[6].(*string)) = f.resource.RouteRevisionID
	*(dest[7].(*string)) = f.resource.SlotID
	*(dest[8].(**string)) = f.resource.CredentialID
	*(dest[9].(*string)) = f.resource.UpstreamID
	*(dest[10].(*string)) = f.resource.State
	*(dest[11].(*[]byte)) = f.resource.Metadata
	*(dest[12].(**time.Time)) = f.resource.ExpiresAt
	*(dest[13].(*time.Time)) = f.resource.CreatedAt
	*(dest[14].(*time.Time)) = f.resource.UpdatedAt
	*(dest[15].(**string)) = f.resource.ContractVersion
	*(dest[16].(**uuid.UUID)) = f.resource.ParentID
	*(dest[17].(**string)) = f.resource.SubmissionID
	if f.resource.TargetID != "" {
		targetID := f.resource.TargetID
		*(dest[18].(**string)) = &targetID
	}
	*(dest[19].(*int64)) = f.resource.MutationVersion
	return nil
}

func TestUpstreamBatchEmptyAndContractValidation(t *testing.T) {
	t.Parallel()

	store := &Store{}
	owner := &Resource{
		UUID:      uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789abc"),
		CreatedAt: time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC),
	}

	t.Run("GetByUpstreamsIncludingDeleted empty inputs", func(t *testing.T) {
		t.Parallel()
		for _, input := range [][]NativeIdentity{nil, {}} {
			out, errs, err := store.GetByUpstreamsIncludingDeleted(t.Context(), input)
			if out != nil || errs != nil || err != nil {
				t.Fatalf("GetByUpstreamsIncludingDeleted(%v) = (%v, %v, %v), want (nil, nil, nil)", input, out, errs, err)
			}
		}
	})

	t.Run("GetReferencesOf empty inputs", func(t *testing.T) {
		t.Parallel()
		for _, input := range [][]ReferenceQuery{nil, {}} {
			out, errs, err := store.GetReferencesOf(t.Context(), input)
			if out != nil || errs != nil || err != nil {
				t.Fatalf("GetReferencesOf(%v) = (%v, %v, %v), want (nil, nil, nil)", input, out, errs, err)
			}
		}
	})

	t.Run("GetByUpstreamsIncludingDeleted single item ErrContract", func(t *testing.T) {
		t.Parallel()
		out, errs, err := store.GetByUpstreamsIncludingDeleted(t.Context(), []NativeIdentity{{UpstreamID: "up-1"}})
		if err != nil {
			t.Fatalf("unexpected batch error: %v", err)
		}
		if len(out) != 1 || out[0] != nil || len(errs) != 1 || !errors.Is(errs[0], ErrContract) {
			t.Fatalf("got (%v, %v), want ([nil], [ErrContract])", out, errs)
		}
	})

	t.Run("GetByUpstreamsIncludingDeleted multi item ErrContract", func(t *testing.T) {
		t.Parallel()
		out, errs, err := store.GetByUpstreamsIncludingDeleted(t.Context(), []NativeIdentity{
			{TargetID: "target-1", UpstreamID: "up-1"},
			{TargetID: "", UpstreamID: "up-2"},
		})
		if out != nil || errs != nil || !errors.Is(err, ErrContract) {
			t.Fatalf("got (%v, %v, %v), want (nil, nil, ErrContract)", out, errs, err)
		}
	})

	t.Run("GetReferencesOf multi item ErrContract on empty TargetID", func(t *testing.T) {
		t.Parallel()
		out, errs, err := store.GetReferencesOf(t.Context(), []ReferenceQuery{
			{Owner: owner, Identity: NativeIdentity{TargetID: "target-1", UpstreamID: "up-1"}},
			{Owner: owner, Identity: NativeIdentity{TargetID: "", UpstreamID: "up-2"}},
		})
		if out != nil || errs != nil || !errors.Is(err, ErrContract) {
			t.Fatalf("got (%v, %v, %v), want (nil, nil, ErrContract)", out, errs, err)
		}
	})

	t.Run("GetReferencesOf multi item ErrContract on nil Owner", func(t *testing.T) {
		t.Parallel()
		out, errs, err := store.GetReferencesOf(t.Context(), []ReferenceQuery{
			{Owner: owner, Identity: NativeIdentity{TargetID: "target-1", UpstreamID: "up-1"}},
			{Owner: nil, Identity: NativeIdentity{TargetID: "target-2", UpstreamID: "up-2"}},
		})
		if out != nil || errs != nil || !errors.Is(err, ErrContract) {
			t.Fatalf("got (%v, %v, %v), want (nil, nil, ErrContract)", out, errs, err)
		}
	})
}

func TestSendUpstreamBatch(t *testing.T) {
	t.Parallel()

	id0 := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789ab0")
	id3 := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789ab3")
	res0 := Resource{
		UUID:       id0,
		Kind:       KindFile,
		UpstreamID: "up-0",
		TargetID:   "target-0",
		Metadata:   json.RawMessage(`{"k":"v0"}`),
	}
	res3 := Resource{
		UUID:       id3,
		Kind:       KindBatch,
		UpstreamID: "up-3",
		TargetID:   "target-3",
		Metadata:   json.RawMessage(`{"k":"v3"}`),
	}

	t.Run("maps ErrNoRows wraps scan errors and isolates per-item failures", func(t *testing.T) {
		t.Parallel()
		scanErr := errors.New("scan failure")
		results := &fakeBatchResults{
			rows: []pgx.Row{
				fakeResourceRow{resource: res0},
				fakeResourceRow{err: pgx.ErrNoRows},
				fakeResourceRow{err: scanErr},
				fakeResourceRow{resource: res3},
			},
		}
		var batch pgx.Batch
		for range 4 {
			batch.Queue("SELECT 1")
		}

		out, errs, err := sendUpstreamBatch(t.Context(), &fakeBatchSender{results: results}, &batch)
		if err != nil {
			t.Fatalf("unexpected batch error: %v", err)
		}
		if len(out) != 4 || len(errs) != 4 {
			t.Fatalf("got len (%d, %d), want (4, 4)", len(out), len(errs))
		}
		if errs[0] != nil || out[0] == nil || out[0].ID != LocalID(KindFile, id0) || out[0].TargetID != "target-0" || out[0].UpstreamID != "up-0" {
			t.Fatalf("item 0 = (%+v, %v), want resource %s", out[0], errs[0], LocalID(KindFile, id0))
		}
		if out[1] != nil || !errors.Is(errs[1], ErrNotFound) {
			t.Fatalf("item 1 = (%+v, %v), want (nil, ErrNotFound)", out[1], errs[1])
		}
		if out[2] != nil || !errors.Is(errs[2], scanErr) || !strings.Contains(errs[2].Error(), "provider resource get by upstream:") {
			t.Fatalf("item 2 = (%+v, %v), want wrapped scanErr", out[2], errs[2])
		}
		if errs[3] != nil || out[3] == nil || out[3].ID != LocalID(KindBatch, id3) || out[3].TargetID != "target-3" || out[3].UpstreamID != "up-3" {
			t.Fatalf("item 3 = (%+v, %v), want resource %s", out[3], errs[3], LocalID(KindBatch, id3))
		}
		if results.closeCalls == 0 {
			t.Fatalf("expected batch results Close to be called")
		}
	})

	t.Run("propagates close error", func(t *testing.T) {
		t.Parallel()
		closeErr := errors.New("connection reset")
		results := &fakeBatchResults{
			rows: []pgx.Row{
				fakeResourceRow{resource: res0},
				fakeResourceRow{resource: res3},
			},
			closeErr: closeErr,
		}
		var batch pgx.Batch
		batch.Queue("SELECT 1")
		batch.Queue("SELECT 2")

		out, errs, err := sendUpstreamBatch(t.Context(), &fakeBatchSender{results: results}, &batch)
		if out != nil || errs != nil || !errors.Is(err, closeErr) {
			t.Fatalf("got (%v, %v, %v), want (nil, nil, closeErr)", out, errs, err)
		}
		if results.closeCalls == 0 {
			t.Fatalf("expected batch results Close to be called")
		}
	})

	t.Run("deferred close runs on panic", func(t *testing.T) {
		t.Parallel()
		results := &fakeBatchResults{
			rows: []pgx.Row{
				fakeResourceRow{panicMsg: "unexpected scan panic"},
			},
		}
		var batch pgx.Batch
		batch.Queue("SELECT 1")

		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected panic, got nil")
			}
			if results.closeCalls != 1 {
				t.Fatalf("closeCalls = %d, want 1", results.closeCalls)
			}
		}()
		_, _, _ = sendUpstreamBatch(t.Context(), &fakeBatchSender{results: results}, &batch)
	})
}

type fakeRowsQuerier struct {
	rows       *fakeResourceRows
	err        error
	queryCalls int
	lastSQL    string
	lastArgs   []any
}

func (f *fakeRowsQuerier) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.queryCalls++
	f.lastSQL = sql
	f.lastArgs = args
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

type fakeResourceRows struct {
	pgx.Rows
	items   []fakeResourceRow
	index   int
	rowsErr error
	closed  bool
}

func (f *fakeResourceRows) Next() bool {
	if f.index >= len(f.items) {
		return false
	}
	f.index++
	return true
}

func (f *fakeResourceRows) Scan(dest ...any) error {
	return f.items[f.index-1].Scan(dest...)
}

func (f *fakeResourceRows) Err() error {
	return f.rowsErr
}

func (f *fakeResourceRows) Close() {
	f.closed = true
}

func TestGetManyResources(t *testing.T) {
	t.Parallel()

	id0 := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789ab0")
	id1 := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789ab1")
	id2 := uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789ab2")
	local0 := LocalID(KindFile, id0)
	local1 := LocalID("vector_store", id1)
	local2 := LocalID(KindFile, id2)

	t.Run("empty lookups skips query", func(t *testing.T) {
		t.Parallel()
		q := &fakeRowsQuerier{}
		for _, input := range [][]LocalLookup{nil, {}} {
			out, errs, err := getManyResources(t.Context(), q, "owner-1", input)
			if out != nil || errs != nil || err != nil {
				t.Fatalf("getManyResources(%v) = (%v, %v, %v), want (nil, nil, nil)", input, out, errs, err)
			}
		}
		if q.queryCalls != 0 {
			t.Fatalf("queryCalls = %d, want 0", q.queryCalls)
		}
	})

	t.Run("all malformed or kind-mismatched skips query", func(t *testing.T) {
		t.Parallel()
		q := &fakeRowsQuerier{}
		out, errs, err := getManyResources(t.Context(), q, "owner-1", []LocalLookup{
			{Kind: KindFile, LocalID: "not-a-local-id"},
			{Kind: KindBatch, LocalID: local0},
			{Kind: KindFile, LocalID: ""},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if q.queryCalls != 0 {
			t.Fatalf("queryCalls = %d, want 0", q.queryCalls)
		}
		if len(out) != 3 || len(errs) != 3 {
			t.Fatalf("got len (%d, %d), want (3, 3)", len(out), len(errs))
		}
		for i := range 3 {
			if out[i] != nil || !errors.Is(errs[i], ErrNotFound) {
				t.Fatalf("item %d = (%v, %v), want (nil, ErrNotFound)", i, out[i], errs[i])
			}
		}
	})

	t.Run("batches mixed valid missing duplicate malformed and kind-mismatched IDs in one query", func(t *testing.T) {
		t.Parallel()
		res0 := Resource{
			UUID:       id0,
			Kind:       KindFile,
			APIKeyID:   "owner-1",
			UpstreamID: "up-file-0",
			TargetID:   "target-1",
			State:      "ready",
			Metadata:   json.RawMessage(`{}`),
		}
		res1 := Resource{
			UUID:       id1,
			Kind:       "vector_store",
			APIKeyID:   "owner-1",
			UpstreamID: "up-vs-1",
			TargetID:   "target-1",
			State:      "ready",
			Metadata:   json.RawMessage(`{}`),
		}
		rows := &fakeResourceRows{
			items: []fakeResourceRow{
				{resource: res0},
				{resource: res1},
			},
		}
		q := &fakeRowsQuerier{rows: rows}
		out, errs, err := getManyResources(t.Context(), q, "owner-1", []LocalLookup{
			{Kind: KindFile, LocalID: local0},
			{Kind: KindFile, LocalID: "bad_id"},
			{Kind: "vector_store", LocalID: local1},
			{Kind: KindFile, LocalID: local2},  // missing from DB
			{Kind: KindFile, LocalID: local0},  // duplicate of index 0
			{Kind: KindBatch, LocalID: local0}, // kind mismatch
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if q.queryCalls != 1 {
			t.Fatalf("queryCalls = %d, want 1", q.queryCalls)
		}
		if !rows.closed {
			t.Fatalf("expected rows.Close to be called")
		}
		if !strings.Contains(q.lastSQL, "id=ANY($1::uuid[])") || !strings.Contains(q.lastSQL, "api_key_id=$2") || !strings.Contains(q.lastSQL, "state<>$3") || !strings.Contains(q.lastSQL, "expires_at IS NULL OR expires_at>now()") {
			t.Fatalf("unexpected SQL: %s", q.lastSQL)
		}
		gotUUIDs, ok := q.lastArgs[0].([]uuid.UUID)
		if !ok || len(gotUUIDs) != 3 || gotUUIDs[0] != id0 || gotUUIDs[1] != id1 || gotUUIDs[2] != id2 {
			t.Fatalf("uuids arg = %#v, want [%v %v %v]", q.lastArgs[0], id0, id1, id2)
		}
		if q.lastArgs[1] != "owner-1" || q.lastArgs[2] != StateDeleted {
			t.Fatalf("args[1:] = %#v, want [owner-1 %q]", q.lastArgs[1:], StateDeleted)
		}
		if errs[0] != nil || out[0] == nil || out[0].ID != local0 || out[0].UpstreamID != "up-file-0" {
			t.Fatalf("item 0 = (%+v, %v), want %s", out[0], errs[0], local0)
		}
		if out[1] != nil || !errors.Is(errs[1], ErrNotFound) {
			t.Fatalf("item 1 = (%+v, %v), want (nil, ErrNotFound)", out[1], errs[1])
		}
		if errs[2] != nil || out[2] == nil || out[2].ID != local1 || out[2].UpstreamID != "up-vs-1" {
			t.Fatalf("item 2 = (%+v, %v), want %s", out[2], errs[2], local1)
		}
		if out[3] != nil || !errors.Is(errs[3], ErrNotFound) {
			t.Fatalf("item 3 = (%+v, %v), want (nil, ErrNotFound)", out[3], errs[3])
		}
		if errs[4] != nil || out[4] == nil || out[4].ID != local0 {
			t.Fatalf("item 4 = (%+v, %v), want duplicate %s", out[4], errs[4], local0)
		}
		if out[5] != nil || !errors.Is(errs[5], ErrNotFound) {
			t.Fatalf("item 5 = (%+v, %v), want (nil, ErrNotFound)", out[5], errs[5])
		}
	})

	t.Run("propagates query and scan errors", func(t *testing.T) {
		t.Parallel()
		queryErr := errors.New("connection refused")
		q := &fakeRowsQuerier{err: queryErr}
		out, errs, err := getManyResources(t.Context(), q, "owner-1", []LocalLookup{{Kind: KindFile, LocalID: local0}})
		if out != nil || errs != nil || !errors.Is(err, queryErr) {
			t.Fatalf("got (%v, %v, %v), want (nil, nil, queryErr)", out, errs, err)
		}

		scanErr := errors.New("scan boom")
		q2 := &fakeRowsQuerier{rows: &fakeResourceRows{items: []fakeResourceRow{{err: scanErr}}}}
		out, errs, err = getManyResources(t.Context(), q2, "owner-1", []LocalLookup{{Kind: KindFile, LocalID: local0}})
		if out != nil || errs != nil || !errors.Is(err, scanErr) {
			t.Fatalf("got (%v, %v, %v), want (nil, nil, scanErr)", out, errs, err)
		}
	})
}
