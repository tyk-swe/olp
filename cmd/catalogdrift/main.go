// Command catalogdrift compares the embedded reference catalog with the models
// each vendor lists today and prints the drift as Markdown. A vendor is
// compared when its API key is in the environment; the weekly catalog-drift
// workflow posts the report to an issue for a maintainer to review.
//
// By default, catalogdrift exits non-zero when no vendor API keys are set so
// missing credentials fail fast instead of overwriting an existing drift issue.
// Pass -allow-no-keys for a local offline retirement and staleness report.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/providers/catalog"
)

// listing is how a vendor lists its models: a GET answered with a JSON
// object holding an array of objects, each naming a model in a field.
type listing struct {
	vendor, key, query string
	header             func(key string) http.Header
	array, id          string
	trimPrefix         string
}

func bearer(key string) http.Header { return http.Header{"Authorization": {"Bearer " + key}} }

var listings = []listing{
	{vendor: "openai", key: "OPENAI_API_KEY", header: bearer, array: "data", id: "id"},
	{vendor: "anthropic", key: "ANTHROPIC_API_KEY", query: "?limit=1000", header: func(key string) http.Header {
		return http.Header{"X-Api-Key": {key}, "Anthropic-Version": {"2023-06-01"}}
	}, array: "data", id: "id"},
	{vendor: "google", key: "GEMINI_API_KEY", query: "?pageSize=1000", header: func(key string) http.Header {
		return http.Header{"X-Goog-Api-Key": {key}}
	}, array: "models", id: "name", trimPrefix: "models/"},
	{vendor: "mistral", key: "MISTRAL_API_KEY", header: bearer, array: "data", id: "id"},
	{vendor: "groq", key: "GROQ_API_KEY", header: bearer, array: "data", id: "id"},
	{vendor: "xai", key: "XAI_API_KEY", header: bearer, array: "data", id: "id"},
	{vendor: "deepseek", key: "DEEPSEEK_API_KEY", header: bearer, array: "data", id: "id"},
	{vendor: "cerebras", key: "CEREBRAS_API_KEY", header: bearer, array: "data", id: "id"},
	{vendor: "moonshot", key: "MOONSHOT_API_KEY", header: bearer, array: "data", id: "id"},
}

func (l listing) url() (string, error) {
	contract, ok := vendors.Lookup(l.vendor)
	if !ok || contract.Endpoint == "" {
		return "", fmt.Errorf("no reviewed endpoint")
	}
	return contract.Endpoint + "/models" + l.query, nil
}

func listingKeyNames() []string {
	keys := make([]string, len(listings))
	for i, l := range listings {
		keys[i] = l.key
	}
	return keys
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "catalogdrift:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 30 * time.Second}
	return runWithProbes(
		ctx,
		args,
		getenv,
		func(ctx context.Context, l listing, key string) ([]string, error) {
			return l.models(ctx, client, key)
		},
		func(ctx context.Context, getenv func(string) string) *codeModeReport {
			return probeCodeMode(ctx, client, defaultCodeModeConfig(), getenv)
		},
		stdout,
		stderr,
	)
}

func runWithFetcher(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	fetch func(context.Context, listing, string) ([]string, error),
	stdout, stderr io.Writer,
) error {
	return runWithProbes(ctx, args, getenv, fetch, nil, stdout, stderr)
}

func runWithProbes(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	fetch func(context.Context, listing, string) ([]string, error),
	runCodeMode func(context.Context, func(string) string) *codeModeReport,
	stdout, stderr io.Writer,
) error {
	flags := flag.NewFlagSet("catalogdrift", flag.ContinueOnError)
	flags.SetOutput(stderr)
	allowNoKeys := flags.Bool("allow-no-keys", false, "allow running with no vendor API keys configured (offline retirement and staleness report only)")
	skipCodeMode := flags.Bool("skip-code-mode", false, "skip read-only code-mode OAuth, coding-plan, and Anthropic beta probes")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}

	type configuredListing struct {
		listing listing
		key     string
	}
	configured := make([]configuredListing, 0, len(listings))
	for _, l := range listings {
		key := strings.TrimSpace(getenv(l.key))
		if key == "" {
			continue
		}
		configured = append(configured, configuredListing{listing: l, key: key})
	}
	if len(configured) == 0 && !*allowNoKeys {
		return fmt.Errorf(
			"no vendor listing credentials provided (set at least one of %s, or pass -allow-no-keys for an offline report)",
			strings.Join(listingKeyNames(), ", "),
		)
	}

	signed, err := catalog.Embedded()
	if err != nil {
		return err
	}
	listed := make(map[string][]string, len(configured))
	for _, item := range configured {
		models, err := fetch(ctx, item.listing, item.key)
		if err != nil {
			return fmt.Errorf("%s: %w", item.listing.vendor, err)
		}
		listed[item.listing.vendor] = models
	}
	now := time.Now()
	report := compareCatalog(signed.Catalog, listed, now)
	if !*skipCodeMode && runCodeMode != nil {
		report.CodeMode = runCodeMode(ctx, getenv)
	}
	_, err = fmt.Fprint(stdout, report.Markdown(signed.Catalog, now))
	return err
}

func (l listing) models(ctx context.Context, client *http.Client, key string) ([]string, error) {
	target, err := l.url()
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header = l.header(key)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listing answered %s", response.Status)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(body, &document); err != nil {
		return nil, fmt.Errorf("listing is not a model list: %w", err)
	}
	var entries []map[string]json.RawMessage
	if json.Unmarshal(document[l.array], &entries) != nil || entries == nil {
		return nil, fmt.Errorf("listing must contain a %s array", l.array)
	}
	models := make([]string, len(entries))
	for i, entry := range entries {
		var id string
		if json.Unmarshal(entry[l.id], &id) != nil || id == "" || id == l.trimPrefix {
			return nil, fmt.Errorf("listing entry %d has no valid %s", i, l.id)
		}
		models[i] = strings.TrimPrefix(id, l.trimPrefix)
	}
	return models, nil
}
