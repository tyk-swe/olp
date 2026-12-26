// Package operatorcli implements management commands over the public SDK.
package cli

import (
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/tyk-swe/olp/management"
)

type Runner struct {
	Getenv func(string) string
	In     io.Reader
	Out    io.Writer
	Err    io.Writer
}

var groups = map[string]string{"keys": "api-keys", "config": "configuration"}

const maxJSONInputBytes = 4 << 20

var (
	errInvalidJSONInput = errors.New("input must contain JSON")
	errLargeJSONInput   = errors.New("JSON input exceeds 4 MiB or cannot be read")
)

// Handles identifies client command groups without loading process configuration.
func Handles(command string) bool {
	if command == "client-env" || command == "code-setup" || command == "api" {
		return true
	}
	if _, ok := groups[command]; ok {
		return true
	}
	return slices.ContainsFunc(management.Operations(), func(op management.Operation) bool { return op.Group == command })
}

// Run dispatches a generated operation or a configuration promotion workflow.
func (runner Runner) Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("a management command is required")
	}
	if args[0] == "client-env" {
		return runner.clientEnv(args[1:])
	}
	if args[0] == "code-setup" {
		return runner.codeSetup(ctx, args[1:])
	}
	if len(args) < 2 || args[1] == "help" || args[1] == "--help" || args[1] == "-h" {
		return runner.help(args[0])
	}
	if args[0] == "config" {
		return runner.configuration(ctx, args[1:])
	}
	if args[0] == "guardrails" && args[1] == "run-fixtures" {
		return runner.guardrailFixtures(ctx, args[2:])
	}
	jsonErrors := runner.Getenv("OLP_CLI_ERROR_FORMAT") == "json"
	failure := runner.generated(ctx, args, jsonErrors)
	if failure == nil {
		return nil
	}
	if !jsonErrors {
		return failure.cause
	}
	return failure
}

func (runner Runner) generated(ctx context.Context, args []string, jsonErrors bool) *commandError {
	group := args[0]
	if alias, ok := groups[group]; ok {
		group = alias
	}
	var found []management.Operation
	for _, operation := range management.Operations() {
		if group == "api" && operation.Name == args[1] || operation.Group == group && (commandName(operation) == args[1] || operation.Name == args[1]) {
			found = append(found, operation)
		}
	}
	if len(found) != 1 {
		return commandFailure(management.InvalidInput, errors.New("unknown or ambiguous command; use olp "+args[0]+" help for contract operation IDs"))
	}
	options, positional, err := parseOptions(args[2:])
	if err != nil {
		return commandFailure(management.InvalidInput, err)
	}
	if err := checkOptions(options, "url", "token", "body", "body-file", "if-match", "idempotency-key", "output", "format", "path", "query", "all-pages"); err != nil {
		return commandFailure(management.InvalidInput, err)
	}
	if len(options["body"]) != 0 && len(options["body-file"]) != 0 {
		return commandFailure(management.InvalidInput, errors.New("use either --body or --body-file"))
	}
	op := found[0]
	allPages, err := allPagesOption(op, options)
	if err != nil {
		return commandFailure(management.InvalidInput, err)
	}
	format := options.one("format")
	if format != "" && format != "json" && (format != "csv" || group != "usage") {
		return commandFailure(management.InvalidInput, errors.New("--format must be json, or csv for usage"))
	}
	input, err := generatedArguments(op, options, positional)
	if err != nil {
		return commandFailure(management.InvalidInput, err)
	}
	body, err := runner.requestBody(options)
	if errors.Is(err, errInvalidJSONInput) || errors.Is(err, errLargeJSONInput) {
		return commandFailure(management.InvalidInput, err)
	}
	if err != nil {
		return commandFailure(management.Local, err)
	}
	input.Body = body
	client, err := runner.client(options)
	if err != nil {
		return commandFailure(management.Local, err)
	}
	if allPages {
		result, failure := collectPages(ctx, client, op, input)
		if failure != nil {
			return failure
		}
		return runner.generatedOutput(result, format, options.one("output"), jsonErrors)
	}
	result, failure := client.CallClassified(ctx, op, input)
	if failure != nil {
		return callFailure(failure)
	}
	return runner.generatedOutput(result, format, options.one("output"), jsonErrors)
}

func generatedArguments(op management.Operation, options options, positional []string) (management.Arguments, error) {
	input := management.Arguments{Path: map[string]string{}, Query: map[string]any{}, IfMatch: options.one("if-match"), IdempotencyKey: options.one("idempotency-key")}
	pathValues := positional
	for _, p := range op.Parameters {
		if p.In == "path" && len(pathValues) > 0 {
			input.Path[p.Name], pathValues = pathValues[0], pathValues[1:]
		}
	}
	if len(pathValues) != 0 {
		return management.Arguments{}, errors.New("too many positional path parameters")
	}
	for _, pair := range options["path"] {
		name, value, ok := strings.Cut(pair, "=")
		if !ok || name == "" {
			return management.Arguments{}, errors.New("--path requires NAME=VALUE")
		}
		if _, exists := input.Path[name]; exists {
			return management.Arguments{}, errors.New("duplicate path parameter")
		}
		input.Path[name] = value
	}
	for _, pair := range options["query"] {
		name, value, ok := strings.Cut(pair, "=")
		if !ok || name == "" {
			return management.Arguments{}, errors.New("--query requires NAME=VALUE")
		}
		var kind string
		for _, parameter := range op.Parameters {
			if parameter.In == "query" && parameter.Name == name {
				kind = parameter.Type
				break
			}
		}
		if kind == "array" {
			previous, _ := input.Query[name].([]string)
			input.Query[name] = append(previous, value)
			continue
		}
		if _, exists := input.Query[name]; exists {
			return management.Arguments{}, errors.New("duplicate scalar query parameter")
		}
		switch kind {
		case "integer", "number":
			input.Query[name] = json.Number(value)
		case "boolean":
			if value != "true" && value != "false" {
				return management.Arguments{}, fmt.Errorf("--query %s requires true or false", name)
			}
			input.Query[name] = value == "true"
		default:
			input.Query[name] = value
		}
	}
	return input, nil
}

func (runner Runner) generatedOutput(result management.Response, format, path string, jsonErrors bool) *commandError {
	if !jsonErrors {
		runner.writeETags(result)
	}
	data, err := formatResponse(result.Body, format)
	if err != nil {
		return commandFailure(management.InvalidResponse, err)
	}
	if jsonErrors && path == "" {
		brokenPipe := make(chan os.Signal, 1)
		signal.Notify(brokenPipe, syscall.SIGPIPE)
		defer signal.Stop(brokenPipe)
	}
	if err := runner.output(path, data); err != nil {
		return commandFailure(management.Local, err)
	}
	if jsonErrors {
		runner.writeETags(result)
	}
	return nil
}

func (runner Runner) writeETags(result management.Response) {
	if result.ETag != "" {
		_, _ = fmt.Fprintln(runner.Err, "ETag:", result.ETag)
	}
	if result.PreviousParentETag != "" {
		_, _ = fmt.Fprintln(runner.Err, "OLP-Previous-Parent-ETag:", result.PreviousParentETag)
	}
	if result.ParentETag != "" {
		_, _ = fmt.Fprintln(runner.Err, "OLP-Parent-ETag:", result.ParentETag)
	}
}

func formatResponse(body json.RawMessage, format string) ([]byte, error) {
	if format == "csv" {
		return usageCSV(body)
	}
	if len(body) > 0 {
		return append(body, '\n'), nil
	}
	return body, nil
}

func (runner Runner) managementURL(opts options) string {
	if _, ok := opts["url"]; ok {
		return opts.one("url")
	}
	return runner.Getenv("OLP_MANAGEMENT_URL")
}

func (runner Runner) client(opts options) (*management.Client, error) {
	endpoint := runner.managementURL(opts)
	if _, ok := opts["token"]; ok {
		return management.NewClientWithToken(endpoint, opts.one("token"))
	}
	if path := runner.Getenv("OLP_MANAGEMENT_TOKEN_FILE"); path != "" {
		token, err := management.ReadTokenFile(path)
		if err != nil {
			return nil, err
		}
		return management.NewClientWithToken(endpoint, token)
	}
	token := runner.Getenv("OLP_MANAGEMENT_TOKEN")
	if token == "" {
		return nil, errors.New("provide --token, OLP_MANAGEMENT_TOKEN_FILE or OLP_MANAGEMENT_TOKEN")
	}
	return management.NewClientWithToken(endpoint, token)
}

func commandName(operation management.Operation) string {
	name := strings.ReplaceAll(operation.Name, "_", "-")
	group := strings.TrimSuffix(operation.Group, "s")
	if before, ok := strings.CutSuffix(name, "-"+group+"s"); ok {
		name = before
	}
	name = strings.TrimSuffix(name, "-"+group)
	if operation.Group == "usage" {
		name = strings.TrimPrefix(name, "usage-")
	}
	if operation.Group == "routes" {
		switch operation.Name {
		case "create_route_draft":
			name = "create-draft"
		case "get_route_draft":
			name = "get-draft"
		case "list_route_drafts":
			name = "list-drafts"
		case "replace_route_draft":
			name = "update-draft"
		default:
			name = strings.TrimSuffix(name, "-route-draft")
		}
	}
	return name
}

func (runner Runner) help(group string) error {
	if alias, ok := groups[group]; ok {
		group = alias
	}
	if _, err := fmt.Fprintln(runner.Out, "usage: olp GROUP COMMAND [PATH_VALUES...] [--path NAME=VALUE] [--query NAME=VALUE]\n"+
		"       [--url ORIGIN] [--token TOKEN] [--body JSON | --body-file FILE|-]\n"+
		"       [--if-match ETAG] [--idempotency-key KEY] [--output FILE]\n"+
		"Contract-required mutation keys must be explicit; retry an uncertain write with the same key and payload."); err != nil {
		return err
	}
	if group == "configuration" {
		if _, err := fmt.Fprintln(runner.Out, "config export [--output FILE]\nconfig import-litellm --file CONFIG.YAML [--output FILE]\nconfig import-portkey --file CONFIG.JSON [--output FILE]\nconfig plan --file DOCUMENT [--format native|litellm|portkey] [--bindings-file FILE] [--external-bindings-file FILE] [--code-bindings-file FILE] [--output PLAN]\nconfig apply --plan-file PLAN --idempotency-key KEY [--bindings-file FILE] [--external-bindings-file FILE] [--code-bindings-file FILE] [--output FILE]"); err != nil {
			return err
		}
	}
	if group == "guardrails" {
		if _, err := fmt.Fprintln(runner.Out, "guardrails run-fixtures --file FIXTURES --baseline-revision REVISION_ID --candidate-revision REVISION_ID [--output REPORT]"); err != nil {
			return err
		}
	}
	for _, op := range management.Operations() {
		if group != "api" && op.Group != group {
			continue
		}
		if supportsAllPages(op) {
			if _, err := fmt.Fprintf(runner.Out, "%s\t%s\t%s %s [--all-pages]\n", commandName(op), op.Name, op.Method, op.Path); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(runner.Out, "%s\t%s\t%s %s\n", commandName(op), op.Name, op.Method, op.Path); err != nil {
			return err
		}
	}
	return nil
}

type options map[string][]string

func (opts options) one(name string) string {
	if len(opts[name]) > 0 {
		return opts[name][0]
	}
	return ""
}

func parseOptions(args []string) (options, []string, error) {
	opts, positional := options{}, []string{}
	for i := 0; i < len(args); i++ {
		argument := args[i]
		if argument == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(argument, "--") {
			positional = append(positional, argument)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(argument, "--"), "=")
		if !hasValue && name == "all-pages" && (i+1 == len(args) || args[i+1] != "true" && args[i+1] != "false") {
			value = "true"
		} else if !hasValue {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "--") {
				return nil, nil, fmt.Errorf("--%s needs a value", name)
			}
			value = args[i]
		}
		if len(opts[name]) > 0 && name != "path" && name != "query" {
			return nil, nil, fmt.Errorf("duplicate --%s", name)
		}
		opts[name] = append(opts[name], value)
	}
	return opts, positional, nil
}

func checkOptions(opts options, names ...string) error {
	for name := range opts {
		if !slices.Contains(names, name) {
			return fmt.Errorf("unknown option --%s", name)
		}
	}
	return nil
}

func (runner Runner) requestBody(opts options) (json.RawMessage, error) {
	if _, ok := opts["body"]; ok {
		return readJSONFrom(strings.NewReader(opts.one("body")), maxJSONInputBytes, errLargeJSONInput)
	}
	if _, ok := opts["body-file"]; !ok {
		return nil, nil
	}
	if opts.one("body-file") != "-" {
		return readJSON(opts.one("body-file"))
	}
	return readJSONFrom(cmp.Or[io.Reader](runner.In, os.Stdin), maxJSONInputBytes, errLargeJSONInput)
}

func readJSON(path string) (json.RawMessage, error) {
	return readBoundedJSON(path, maxJSONInputBytes, errLargeJSONInput)
}

func readBoundedJSON(path string, limit int, sizeError error) (json.RawMessage, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open JSON input file")
	}
	defer func() { _ = file.Close() }()
	return readJSONFrom(file, limit, sizeError)
}

func readJSONFrom(input io.Reader, limit int, sizeError error) (json.RawMessage, error) {
	data, err := io.ReadAll(io.LimitReader(input, int64(limit)+1))
	if err != nil {
		return nil, sizeError
	}
	if len(data) > limit {
		return nil, sizeError
	}
	if !json.Valid(data) {
		return nil, errInvalidJSONInput
	}
	return data, nil
}

func (runner Runner) output(path string, data []byte) error {
	if path == "" {
		_, err := runner.Out.Write(data)
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".olp-output-*")
	if err != nil {
		return errors.New("cannot create output file")
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if _, err = file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func usageCSV(raw json.RawMessage) ([]byte, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return nil, errors.New("usage response must be an object")
	}
	rows := []map[string]json.RawMessage{}
	if items, ok := body["items"]; ok {
		if err := json.Unmarshal(items, &rows); err != nil || rows == nil {
			return nil, errors.New("usage items must be objects")
		}
	} else {
		rows = append(rows, body)
	}
	columns := []string{}
	for _, row := range rows {
		if row == nil {
			return nil, errors.New("usage items must be objects")
		}
		for name := range row {
			if !slices.Contains(columns, name) {
				columns = append(columns, name)
			}
		}
	}
	slices.Sort(columns)
	var out strings.Builder
	writer := csv.NewWriter(&out)
	if err := writer.Write(columns); err != nil {
		return nil, err
	}
	for _, row := range rows {
		values := make([]string, len(columns))
		for i, name := range columns {
			value := row[name]
			if len(value) == 0 || string(value) == "null" {
				continue
			}
			if err := json.Unmarshal(value, &values[i]); err != nil {
				values[i] = string(value)
			}
			trimmed := strings.TrimLeftFunc(values[i], func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\uFEFF' })
			if trimmed != "" && strings.ContainsAny(trimmed[:1], "=+-@") {
				values[i] = "'" + values[i]
			}
		}
		if err := writer.Write(values); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	return []byte(out.String()), writer.Error()
}
