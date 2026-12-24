package guardrails

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/management"
)

func TestBuiltinSecretCategoriesMatchDocs(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "use", "guardrails.md"))
	if err != nil {
		t.Fatal(err)
	}
	var secretRow string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.HasPrefix(line, "| `builtin.secrets` |") {
			secretRow = line
			break
		}
	}
	if secretRow == "" {
		t.Fatal("docs/use/guardrails.md is missing the builtin.secrets row")
	}
	start := strings.Index(secretRow, "`categories` (")
	if start < 0 {
		t.Fatalf("builtin.secrets row does not list categories: %s", secretRow)
	}
	rest := secretRow[start+len("`categories` ("):]
	end := strings.IndexByte(rest, ')')
	if end < 0 {
		t.Fatalf("builtin.secrets categories list is unterminated: %s", secretRow)
	}
	codeRe := regexp.MustCompile("`([^`]+)`")
	matches := codeRe.FindAllStringSubmatch(rest[:end], -1)
	documented := make([]string, 0, len(matches))
	for _, m := range matches {
		documented = append(documented, m[1])
	}
	slices.Sort(documented)
	want := slices.Sorted(maps.Keys(secretPatterns))
	if !slices.Equal(documented, want) {
		t.Fatalf("docs/use/guardrails.md builtin.secrets categories = %v, want %v", documented, want)
	}
	cfg, err := json.Marshal(entityConfig{Categories: documented})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compileEntities(secretPatterns)(cfg); err != nil {
		t.Fatalf("compileEntities(secretPatterns) rejected documented categories: %v", err)
	}
}

func TestVocabularyMatchesManagementContract(t *testing.T) {
	checkVocabulary(t, publishedEnum(t, "GuardrailPolicyEntry", "phase"), map[guardrail.Phase]contract.GuardrailPolicyEntryPhase{
		guardrail.Input:         contract.GuardrailPolicyEntryPhaseInput,
		guardrail.InputParallel: contract.GuardrailPolicyEntryPhaseInputParallel,
		guardrail.Output:        contract.GuardrailPolicyEntryPhaseOutput,
		guardrail.OutputStream:  contract.GuardrailPolicyEntryPhaseOutputStream,
	})
	checkVocabulary(t, publishedEnum(t, "GuardrailPolicyEntry", "action"), map[guardrail.Action]contract.GuardrailPolicyEntryAction{
		guardrail.Block:    contract.GuardrailPolicyEntryActionBlock,
		guardrail.Redact:   contract.GuardrailPolicyEntryActionRedact,
		guardrail.Mask:     contract.GuardrailPolicyEntryActionMask,
		guardrail.Annotate: contract.GuardrailPolicyEntryActionAnnotate,
	})
	checkVocabulary(t, publishedEnum(t, "CreateGuardrailRequest", "on_error"), map[guardrail.OnError]contract.CreateGuardrailRequestOnError{
		guardrail.FailClosed: contract.CreateGuardrailRequestOnErrorFailClosed,
		guardrail.FailOpen:   contract.CreateGuardrailRequestOnErrorFailOpen,
	})
	checkVocabulary(t, publishedEnum(t, "GuardrailEvidence", "outcome"), map[guardrail.Outcome]contract.GuardrailEvidenceOutcome{
		guardrail.Passed:       contract.GuardrailEvidenceOutcomePassed,
		guardrail.Blocked:      contract.GuardrailEvidenceOutcomeBlocked,
		guardrail.Redacted:     contract.GuardrailEvidenceOutcomeRedacted,
		guardrail.Masked:       contract.GuardrailEvidenceOutcomeMasked,
		guardrail.Annotated:    contract.GuardrailEvidenceOutcomeAnnotated,
		guardrail.Monitored:    contract.GuardrailEvidenceOutcomeMonitored,
		guardrail.FailedOpen:   contract.GuardrailEvidenceOutcomeFailedOpen,
		guardrail.FailedClosed: contract.GuardrailEvidenceOutcomeFailedClosed,
		guardrail.Skipped:      contract.GuardrailEvidenceOutcomeSkipped,
	})
	checkVocabulary(t, publishedEnum(t, "GuardrailAttachment", "scope"), map[guardrail.Scope]contract.GuardrailAttachmentScope{
		guardrail.InstallationScope: contract.GuardrailAttachmentScopeInstallation,
		guardrail.OrganizationScope: contract.GuardrailAttachmentScopeOrganization,
		guardrail.ProjectScope:      contract.GuardrailAttachmentScopeProject,
		guardrail.RouteScope:        contract.GuardrailAttachmentScopeRoute,
		guardrail.ToolsetScope:      contract.GuardrailAttachmentScopeToolset,
		guardrail.KeyScope:          contract.GuardrailAttachmentScopeApiKey,
	})
}

type publishedValues struct {
	name   string
	values []string
}

func publishedEnum(t *testing.T, schema, property string) publishedValues {
	t.Helper()
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &document); err != nil {
		t.Fatal(err)
	}
	var enum struct {
		Enum []string `json:"enum"`
	}
	name := schema + "." + property
	if err := json.Unmarshal(document.Components.Schemas[schema].Properties[property], &enum); err != nil || len(enum.Enum) == 0 {
		t.Fatalf("%s publishes no enum: %v", name, err)
	}
	return publishedValues{name: name, values: enum.Enum}
}

func checkVocabulary[T interface {
	~string
	Valid() bool
}, C ~string](t *testing.T, published publishedValues, bound map[T]C) {
	t.Helper()
	for ours, theirs := range bound {
		if string(ours) != string(theirs) {
			t.Errorf("%s: the vocabulary says %q where the contract says %q", published.name, ours, theirs)
		}
	}
	if len(bound) != len(published.values) {
		t.Errorf("%s publishes %v, the vocabulary names %d values", published.name, published.values, len(bound))
	}
	for _, value := range published.values {
		if _, named := bound[T(value)]; !named {
			t.Errorf("%s publishes %q, which the vocabulary does not name", published.name, value)
		}
		if !T(value).Valid() {
			t.Errorf("%s publishes %q, which the vocabulary rejects", published.name, value)
		}
	}
	if unpublished := T(published.values[0] + "-unpublished"); unpublished.Valid() {
		t.Errorf("%s does not publish %q, which the vocabulary accepts", published.name, unpublished)
	}
}
