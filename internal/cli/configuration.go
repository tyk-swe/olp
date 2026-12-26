package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/management"
)

const maxSavedPlanBytes = 32 << 20

var errLargeSavedPlan = fmt.Errorf("saved configuration plan exceeds %d MiB or cannot be read", maxSavedPlanBytes>>20)

// SavedPlan contains portable, non-secret desired state and the destination
// digest observed at planning. Bindings are supplied separately at each stage.
type SavedPlan struct {
	Version                int                                `json:"version"`
	Destination            string                             `json:"destination"`
	DestinationDigest      string                             `json:"destination_digest"`
	CodeBindingsDigest     string                             `json:"code_bindings_digest"`
	ExternalBindingsDigest string                             `json:"external_bindings_digest"`
	IntentDigest           string                             `json:"intent_digest"`
	Document               json.RawMessage                    `json:"document"`
	Plan                   contract.ConfigurationPlanResponse `json:"plan"`
}

func (runner Runner) configuration(ctx context.Context, args []string) error {
	opts, positional, err := parseOptions(args[1:])
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return errors.New("configuration commands take named file options")
	}
	if err = checkOptions(opts, "url", "token", "file", "format", "plan-file", "bindings-file", "external-bindings-file", "code-bindings-file", "output", "idempotency-key"); err != nil {
		return err
	}
	client, err := runner.client(opts)
	if err != nil {
		return err
	}
	call := func(name string, body any) (management.Response, error) {
		operation, ok := management.Lookup(name)
		if !ok {
			return management.Response{}, errors.New("configuration operation missing from contract")
		}
		var encoded []byte
		if body != nil {
			encoded, err = json.Marshal(body)
			if err != nil {
				return management.Response{}, err
			}
		}
		return client.Call(ctx, operation, management.Arguments{Body: encoded, IdempotencyKey: opts.one("idempotency-key")})
	}
	if args[0] == "export" {
		result, err := call("export_configuration", nil)
		if err != nil {
			return err
		}
		return runner.output(opts.one("output"), append(result.Body, '\n'))
	}
	if args[0] == "import-litellm" {
		return runner.importLiteLLM(opts, call)
	}
	if args[0] == "import-portkey" {
		return runner.importPortkey(opts, call)
	}
	bindings := map[string]string{}
	if path := opts.one("bindings-file"); path != "" {
		data, err := readJSON(path)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &bindings); err != nil {
			return errors.New("bindings file must be an object of secret strings")
		}
	}
	saved, err := runner.loadSavedPlan(args[0], opts, call)
	if err != nil {
		return err
	}

	externalBindings := map[string]any{}
	if path := opts.one("external-bindings-file"); path != "" {
		data, err := readJSON(path)
		if err != nil {
			return err
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if decoder.Decode(&externalBindings) != nil {
			return errors.New("external bindings file must be an object of external secret references")
		}
	}
	verifyOrRecord := func(action string, value any, savedDigest *string, changedMsg string) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(encoded)
		digest := hex.EncodeToString(sum[:])
		if action == "plan" {
			*savedDigest = digest
			return nil
		}
		if *savedDigest != digest {
			return errors.New(changedMsg)
		}
		return nil
	}
	if err := verifyOrRecord(args[0], externalBindings, &saved.ExternalBindingsDigest, "external credential bindings changed since planning; compute a new plan"); err != nil {
		return err
	}
	codeBindings, err := readCodeBindings(opts.one("code-bindings-file"))
	if err != nil {
		return err
	}
	if err := verifyOrRecord(args[0], codeBindings, &saved.CodeBindingsDigest, "code destination bindings changed since planning, compute a new plan"); err != nil {
		return err
	}

	request := map[string]any{"document": saved.Document, "expected_digest": saved.DestinationDigest, "secret_bindings": bindings, "external_credential_bindings": externalBindings, "code_bindings": codeBindings}
	return runner.sendConfiguration(args[0], opts, saved, request, call)
}

// savedIntentDigest checks local consistency, not authorization or authenticity.
// Compact removes formatting but retains native object order and exact scalar
// lexemes inside the raw desired document.
func savedIntentDigest(saved SavedPlan) (string, error) {
	saved.IntentDigest = ""
	var document bytes.Buffer
	if err := json.Compact(&document, saved.Document); err != nil {
		return "", err
	}
	saved.Document = document.Bytes()
	encoded, err := json.Marshal(saved)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func readCodeBindings(path string) (contract.ConfigurationCodeBindings, error) {
	if path == "" {
		return contract.ConfigurationCodeBindings{}, nil
	}
	data, err := readJSON(path)
	if err != nil {
		return contract.ConfigurationCodeBindings{}, err
	}
	var bindings contract.ConfigurationCodeBindings
	if err := oif.DecodeStrict(data, &bindings); err != nil {
		return contract.ConfigurationCodeBindings{}, errors.New("code bindings must map credentials, users and api_keys to destination UUIDs")
	}
	return bindings, nil
}

func (runner Runner) loadSavedPlan(command string, opts options, call func(string, any) (management.Response, error)) (SavedPlan, error) {
	var saved SavedPlan
	switch command {
	case "plan":
		if opts.one("file") == "" {
			return SavedPlan{}, errors.New("config plan requires --file DOCUMENT")
		}
		data, err := runner.loadPlanDocument(opts, call)
		if err != nil {
			return SavedPlan{}, err
		}
		exported, err := call("export_configuration", nil)
		if err != nil {
			return SavedPlan{}, err
		}
		var destination contract.ConfigurationExportResponse
		if err = json.Unmarshal(exported.Body, &destination); err != nil || destination.Digest == "" {
			return SavedPlan{}, errors.New("destination export has no digest")
		}
		saved = SavedPlan{Version: 1, Destination: strings.TrimSuffix(runner.managementURL(opts), "/"), DestinationDigest: destination.Digest, Document: data}
	case "apply":
		if opts.one("plan-file") == "" {
			return SavedPlan{}, errors.New("config apply requires --plan-file PLAN")
		}
		data, err := readBoundedJSON(opts.one("plan-file"), maxSavedPlanBytes, errLargeSavedPlan)
		if err != nil {
			return SavedPlan{}, err
		}
		if err = json.Unmarshal(data, &saved); err != nil || saved.Version != 1 || saved.DestinationDigest == "" || saved.Plan.Digest == "" || len(saved.Document) == 0 || saved.IntentDigest == "" {
			return SavedPlan{}, errors.New("invalid saved configuration plan; compute a new plan")
		}
		intentDigest, err := savedIntentDigest(saved)
		if err != nil || intentDigest != saved.IntentDigest {
			return SavedPlan{}, errors.New("saved configuration intent changed; compute a new plan")
		}
		if strings.TrimSuffix(saved.Destination, "/") != strings.TrimSuffix(runner.managementURL(opts), "/") {
			return SavedPlan{}, errors.New("saved plan was computed for a different destination")
		}
		if len(saved.Plan.Blockers) != 0 || len(saved.Plan.Conflicts) != 0 {
			return SavedPlan{}, errors.New("saved plan has conflicts or blockers")
		}
	default:
		return SavedPlan{}, errors.New("unknown config command; use export, import-litellm, import-portkey, plan or apply")
	}
	return saved, nil
}

type translatedLiteLLM struct {
	Document            json.RawMessage                  `json:"document"`
	RequiredCredentials []contract.LiteLLMCredentialSlot `json:"required_credentials"`
	Warnings            []contract.LiteLLMImportWarning  `json:"warnings"`
}

type translatedPortkey struct {
	Document            json.RawMessage                  `json:"document"`
	RequiredCredentials []contract.PortkeyCredentialSlot `json:"required_credentials"`
	Warnings            []contract.PortkeyImportWarning  `json:"warnings"`
}

func (runner Runner) translateLiteLLMFile(path string, call func(string, any) (management.Response, error)) (translatedLiteLLM, error) {
	raw, err := readBoundedBytes(path, maxJSONInputBytes, errLargeYAMLInput)
	if err != nil {
		return translatedLiteLLM{}, err
	}
	result, err := call("import_litellm_configuration", contract.LiteLLMImportRequest{Yaml: string(raw)})
	if err != nil {
		return translatedLiteLLM{}, err
	}
	var translated translatedLiteLLM
	if err := json.Unmarshal(result.Body, &translated); err != nil || len(translated.Document) == 0 {
		return translatedLiteLLM{}, errors.New("invalid LiteLLM translation response")
	}
	if runner.Err != nil {
		for _, w := range translated.Warnings {
			_, _ = fmt.Fprintf(runner.Err, "warning [%s]: %s\n", w.Path, w.Message)
		}
	}
	return translated, nil
}

func (runner Runner) translatePortkeyFile(path string, call func(string, any) (management.Response, error)) (translatedPortkey, error) {
	raw, err := readBoundedBytes(path, maxJSONInputBytes, errLargeJSONInput)
	if err != nil {
		return translatedPortkey{}, err
	}
	result, err := call("import_portkey_configuration", contract.PortkeyImportRequest{Json: string(raw)})
	if err != nil {
		return translatedPortkey{}, err
	}
	var translated translatedPortkey
	if err := json.Unmarshal(result.Body, &translated); err != nil || len(translated.Document) == 0 {
		return translatedPortkey{}, errors.New("invalid Portkey translation response")
	}
	if runner.Err != nil {
		for _, w := range translated.Warnings {
			_, _ = fmt.Fprintf(runner.Err, "warning [%s]: %s\n", w.Path, w.Message)
		}
	}
	return translated, nil
}

func (runner Runner) loadPlanDocument(opts options, call func(string, any) (management.Response, error)) (json.RawMessage, error) {
	switch format := strings.ToLower(strings.TrimSpace(opts.one("format"))); format {
	case "", "native", "json":
		data, err := readJSON(opts.one("file"))
		if err != nil {
			return nil, err
		}
		var envelope struct {
			Document json.RawMessage `json:"document"`
		}
		if err = json.Unmarshal(data, &envelope); err != nil {
			return nil, errors.New("configuration must be an object")
		}
		if len(envelope.Document) != 0 {
			return envelope.Document, nil
		}
		return data, nil
	case "litellm":
		translated, err := runner.translateLiteLLMFile(opts.one("file"), call)
		if err != nil {
			return nil, err
		}
		return translated.Document, nil
	case "portkey":
		translated, err := runner.translatePortkeyFile(opts.one("file"), call)
		if err != nil {
			return nil, err
		}
		return translated.Document, nil
	default:
		return nil, errors.New("--format must be native, litellm, or portkey")
	}
}

func (runner Runner) importLiteLLM(opts options, call func(string, any) (management.Response, error)) error {
	if opts.one("file") == "" {
		return errors.New("config import-litellm requires --file CONFIG.YAML")
	}
	translated, err := runner.translateLiteLLMFile(opts.one("file"), call)
	if err != nil {
		return err
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, translated.Document, "", "  "); err != nil {
		return err
	}
	formatted.WriteByte('\n')
	return runner.output(opts.one("output"), formatted.Bytes())
}

func (runner Runner) importPortkey(opts options, call func(string, any) (management.Response, error)) error {
	if opts.one("file") == "" {
		return errors.New("config import-portkey requires --file CONFIG.JSON")
	}
	translated, err := runner.translatePortkeyFile(opts.one("file"), call)
	if err != nil {
		return err
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, translated.Document, "", "  "); err != nil {
		return err
	}
	formatted.WriteByte('\n')
	return runner.output(opts.one("output"), formatted.Bytes())
}

var errLargeYAMLInput = errors.New("YAML input exceeds 4 MiB or cannot be read")

func readBoundedBytes(path string, limit int, sizeError error) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open input file")
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, sizeError
	}
	if len(data) > limit {
		return nil, sizeError
	}
	return data, nil
}
func (runner Runner) sendConfiguration(command string, opts options, saved SavedPlan, request map[string]any, call func(string, any) (management.Response, error)) error {
	if command == "apply" {
		// The server checks current authority, exact replay and destination
		// preconditions in that order. Replanning here would block recovery of
		// our own committed mutation after its response was lost.
		result, err := call("apply_configuration", request)
		if err != nil {
			return err
		}
		return runner.output(opts.one("output"), append(result.Body, '\n'))
	}
	result, err := call("plan_configuration", request)
	if err != nil {
		return err
	}
	var plan contract.ConfigurationPlanResponse
	if err = json.Unmarshal(result.Body, &plan); err != nil || plan.Digest == "" {
		return errors.New("invalid configuration plan response")
	}
	if command == "plan" {
		saved.Plan = plan
		saved.IntentDigest, err = savedIntentDigest(saved)
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(saved, "", "  ")
		if err != nil {
			return err
		}
		if len(data)+1 > maxSavedPlanBytes {
			return errLargeSavedPlan
		}
		if err = runner.output(opts.one("output"), append(data, '\n')); err != nil {
			return err
		}
		if len(plan.Conflicts) != 0 || len(plan.Blockers) != 0 {
			return errors.New("configuration plan has conflicts or blockers")
		}
		return nil
	}
	return errors.New("unknown config command")
}
