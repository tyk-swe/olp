package source

import (
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/shopspring/decimal"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const (
	azureMaxDocument   = 16384
	azureMaxManifests  = 1000
	azureMaxFiles      = 200
	azureMaxRows       = 2_000_000
	azureMaxCompressed = 128 << 20
	azureMaxExpanded   = 512 << 20
	azureMaxAggregates = 100_000
	azureTimeout       = time.Minute
)

var (
	azureStorageAccount  = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	azureContainer       = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,61}[a-z0-9])$`)
	azureResourceScope   = regexp.MustCompile(`(?i)^/(?:providers/Microsoft\.Billing/billingAccounts/[^/]+(?:/billingProfiles/[^/]+(?:/invoiceSections/[^/]+)?|/departments/[^/]+|/enrollmentAccounts/[^/]+)?|providers/Microsoft\.Management/managementGroups/[^/]+|subscriptions/[0-9a-f-]{36}(?:/resourceGroups/[^/]+)?)$`)
	blobLabel            = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	azureRequiredColumns = []string{"date", "subscriptionid", "metercategory", "metersubcategory", "meterid", "chargetype", "billingcurrency", "costinbillingcurrency"}
)

type azureScope struct {
	BillingScope    string   `json:"billing_scope"`
	ExportName      string   `json:"export_name"`
	StorageAccount  string   `json:"storage_account"`
	Container       string   `json:"container"`
	Prefix          string   `json:"prefix,omitempty"`
	SubscriptionIDs []string `json:"subscription_ids,omitempty"`
}

func validBlobHost(host string) bool {
	if !strings.Contains(host, ".") {
		return azureStorageAccount.MatchString(host)
	}
	return len(host) <= 253 && !slices.ContainsFunc(strings.Split(host, "."), func(label string) bool { return !blobLabel.MatchString(label) })
}

func validAzurePath(value string, allowSlash bool) bool {
	return len(value) <= 1024 && !strings.ContainsAny(value, "\\?#\x00\r\n") && (allowSlash || !strings.Contains(value, "/")) &&
		!slices.ContainsFunc(strings.Split(value, "/"), func(part string) bool { return part == "." || part == ".." })
}

func validAzureUUID(value string) bool {
	return ids.ValidOrNil(strings.ToLower(value))
}

func parseAzureScope(raw json.RawMessage) (azureScope, error) {
	var scope azureScope
	if len(raw) > azureMaxDocument || oif.DecodeStrict(raw, &scope) != nil || !azureResourceScope.MatchString(scope.BillingScope) ||
		!validAzurePath(scope.BillingScope, true) || scope.ExportName == "" || !validAzurePath(scope.ExportName, false) ||
		!validBlobHost(scope.StorageAccount) || !azureContainer.MatchString(scope.Container) ||
		strings.Contains(scope.Container, "--") || !validAzurePath(scope.Prefix, true) || len(scope.SubscriptionIDs) > 100 {
		return azureScope{}, problem.Invalid("scope", "Provide a billing scope, export name, storage account, container, and optional prefix and subscription IDs.")
	}
	if strings.HasPrefix(strings.ToLower(scope.BillingScope), "/subscriptions/") {
		if !validAzureUUID(strings.Split(scope.BillingScope, "/")[2]) {
			return azureScope{}, problem.Invalid("scope.billing_scope", "The subscription billing scope must contain a valid subscription ID.")
		}
	}
	if slices.ContainsFunc(scope.SubscriptionIDs, func(id string) bool { return !validAzureUUID(id) }) {
		return azureScope{}, problem.Invalid("scope.subscription_ids", "Subscription IDs must be UUIDs.")
	}
	var subscriptions []string
	if len(scope.SubscriptionIDs) > 0 {
		subscriptions = make([]string, len(scope.SubscriptionIDs))
		for i, id := range scope.SubscriptionIDs {
			subscriptions[i] = strings.ToLower(id)
		}
		slices.Sort(subscriptions)
		subscriptions = slices.Compact(subscriptions)
	}
	return azureScope{
		BillingScope:    scope.BillingScope,
		ExportName:      scope.ExportName,
		StorageAccount:  scope.StorageAccount,
		Container:       scope.Container,
		Prefix:          strings.Trim(scope.Prefix, "/"),
		SubscriptionIDs: subscriptions,
	}, nil
}

type azureCredential struct {
	AuthMode     string `json:"auth_mode"`
	TenantID     string `json:"tenant_id,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
}

func azureCredentialPart(value string, limit int) bool {
	return len(value) > 0 && len(value) <= limit && !strings.ContainsAny(value, "\x00\r\n")
}

func parseAzureCredential(text string) (azureCredential, error) {
	var doc azureCredential
	if len(text) > azureMaxDocument || oif.DecodeStrict(json.RawMessage(text), &doc) != nil {
		return azureCredential{}, problem.Invalid("credential", "Provide an Azure credential document.")
	}
	switch doc.AuthMode {
	case "azure_default":
		if doc.TenantID != "" || doc.ClientID != "" || doc.ClientSecret != "" {
			return azureCredential{}, problem.Invalid("credential", "azure_default does not accept client credentials.")
		}
		return azureCredential{AuthMode: "azure_default"}, nil
	case "azure_client_secret":
		if !azureCredentialPart(doc.TenantID, 128) || !azureCredentialPart(doc.ClientID, 128) || !azureCredentialPart(doc.ClientSecret, 1024) {
			return azureCredential{}, problem.Invalid("credential", "azure_client_secret requires tenant_id, client_id, and client_secret.")
		}
		return doc, nil
	default:
		return azureCredential{}, problem.Invalid("credential", "Choose azure_default or azure_client_secret.")
	}
}

func (c azureCredential) azureAuth() (connectors.AuthMode, []byte, error) {
	mode := connectors.AuthAzureDefault
	if c.AuthMode == "azure_client_secret" {
		mode = connectors.AuthAzureClientSecret
	}
	secret, err := json.Marshal(struct {
		TenantID     string `json:"tenant_id"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}{TenantID: c.TenantID, ClientID: c.ClientID, ClientSecret: c.ClientSecret})
	return mode, secret, err
}

type azureManifest struct {
	ByteCount    int64 `json:"byteCount"`
	BlobCount    int   `json:"blobCount"`
	DataRowCount int64 `json:"dataRowCount"`
	ExportConfig struct {
		ExportName string `json:"exportName"`
		ResourceID string `json:"resourceId"`
		Type       string `json:"type"`
	} `json:"exportConfig"`
	DeliveryConfig struct {
		FileFormat      string `json:"fileFormat"`
		CompressionMode string `json:"compressionMode"`
		ContainerURI    string `json:"containerUri"`
	} `json:"deliveryConfig"`
	RunInfo struct {
		SubmittedTime string `json:"submittedTime"`
		RunID         string `json:"runId"`
		StartDate     string `json:"startDate"`
		EndDate       string `json:"endDate"`
	} `json:"runInfo"`
	Blobs []azureBlob `json:"blobs"`
}

type azureBlob struct {
	BlobName     string `json:"blobName"`
	ByteCount    int64  `json:"byteCount"`
	DataRowCount int64  `json:"dataRowCount"`
}

type azureRun struct {
	manifest  azureManifest
	start     time.Time
	end       time.Time
	submitted time.Time
}

type azureTotals struct {
	files      int
	rows       int64
	compressed int64
	expanded   int64
	aggregates int
}

type azureExport struct {
	container *container.Client
	scope     azureScope
	totals    *azureTotals
}

type azureTransport struct {
	client *http.Client
	auth   *transport.Auth
	mode   connectors.AuthMode
	secret []byte
}

type azureLimitedBody struct {
	io.Reader
	io.Closer
}

func (t azureTransport) Do(req *http.Request) (*http.Response, error) {
	if _, err := t.auth.ApplyAzureStorage(req.Context(), req, t.mode, t.secret); err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	if req.URL.Query().Get("comp") == "list" || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body = azureLimitedBody{Reader: io.LimitReader(resp.Body, maxBodyBytes+1), Closer: resp.Body}
	}
	return resp, nil
}

func readAzure(ctx context.Context, req Cloud, scope azureScope, credential azureCredential, emit func(Period) error) (*Resume, error) {
	endpoint := "https://" + scope.StorageAccount
	if !strings.Contains(scope.StorageAccount, ".") {
		endpoint += ".blob.core.windows.net"
	}
	client, err := req.Client(endpoint)
	if err != nil {
		return nil, fail(CodeEndpoint, err)
	}
	mode, secret, err := credential.azureAuth()
	if err != nil {
		return nil, fail(CodeCredential, err)
	}
	ctx, cancel := context.WithTimeout(ctx, azureTimeout)
	defer cancel()
	bounded := *client
	bounded.Timeout = RequestTimeout
	storage, err := azblob.NewClientWithNoCredential(endpoint, &azblob.ClientOptions{ClientOptions: azcore.ClientOptions{
		Transport: azureTransport{client: &bounded, auth: req.Auth, mode: mode, secret: secret},
		Retry:     policy.RetryOptions{MaxRetries: -1},
	}})
	if err != nil {
		return nil, fail(CodeEndpoint, errors.New("invalid Azure storage endpoint"))
	}
	export := azureExport{container: storage.ServiceClient().NewContainerClient(scope.Container), scope: scope, totals: &azureTotals{}}
	months, byMonth, err := export.list(ctx, pendingMonths(req))
	if err != nil {
		return nil, err
	}
	if len(months) == 0 {
		return nil, fail(CodeResponse, errors.New("no Azure export manifests found"))
	}
	return walkMonths(req, months, len(months), func(month time.Time) error {
		return export.month(ctx, req, byMonth[month], emit)
	})
}

func (e azureExport) month(ctx context.Context, req Cloud, names []string, emit func(Period) error) error {
	runs, err := e.runs(ctx, names)
	if err != nil {
		return err
	}
	for index, run := range runs {
		days, lines, err := e.read(ctx, req, run)
		if errors.Is(err, errMissing) && index+1 < len(runs) {
			continue
		}
		if err != nil {
			return err
		}
		e.totals.aggregates += lines
		return emit(Period{Days: days, Revision: &Revision{PeriodStart: day(run.start), ID: run.manifest.RunInfo.RunID, OrderingAt: run.submitted}})
	}
	return nil
}

func (e azureExport) monthPrefix(month time.Time) string {
	return strings.Trim(strings.Join([]string{e.scope.Prefix, e.scope.ExportName}, "/"), "/") + "/" + month.Format("20060102") + "-"
}

func (e azureExport) list(ctx context.Context, pending []time.Time) ([]time.Time, map[time.Time][]string, error) {
	byMonth := make(map[time.Time][]string, len(pending))
	months := make([]time.Time, 0, len(pending))
	total := 0
	for _, month := range pending {
		prefix := e.monthPrefix(month)
		pager := e.container.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix})
		var names []string
		for pages := 0; pager.More(); pages++ {
			if pages >= maxPages {
				return nil, nil, fail(CodeResponse, errors.New("too many listing pages"))
			}
			result, err := pager.NextPage(ctx)
			if err != nil {
				return nil, nil, storageFailure(ctx, err)
			}
			if result.NextMarker != nil && len(*result.NextMarker) > 2048 {
				return nil, nil, fail(CodeResponse, errors.New("invalid listing continuation"))
			}
			if result.Segment == nil || slices.ContainsFunc(result.Segment.BlobItems, func(blob *container.BlobItem) bool { return blob == nil || blob.Name == nil }) {
				return nil, nil, fail(CodeResponse, errors.New("invalid Azure listing"))
			}
			for _, blob := range result.Segment.BlobItems {
				name := *blob.Name
				if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(strings.ToLower(name), "manifest.json") {
					continue
				}
				if !validAzurePath(name, true) || total >= azureMaxManifests {
					return nil, nil, fail(CodeResponse, errors.New("too many or invalid export manifests"))
				}
				total++
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			months = append(months, month)
			byMonth[month] = names
		}
	}
	return months, byMonth, nil
}

func (e azureExport) runs(ctx context.Context, names []string) ([]azureRun, error) {
	runs := make([]azureRun, 0, len(names))
	for _, name := range names {
		run, err := e.manifest(ctx, name)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	slices.SortFunc(runs, func(a, b azureRun) int { return b.submitted.Compare(a.submitted) })
	return runs, nil
}

func azureTime(value string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02", "01/02/2006"} {
		if date, err := time.Parse(layout, value); err == nil {
			return date.UTC(), nil
		}
	}
	return time.Time{}, errors.New("invalid Azure date")
}

func (e azureExport) document(ctx context.Context, name string) (azureManifest, error) {
	response, err := e.container.NewBlobClient(name).DownloadStream(ctx, nil)
	if err != nil {
		return azureManifest{}, storageFailure(ctx, err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBodyBytes+1))
	if err != nil {
		return azureManifest{}, storageFailure(ctx, err)
	}
	var manifest azureManifest
	if len(data) > maxBodyBytes || json.Unmarshal(data, &manifest) != nil {
		return azureManifest{}, fail(CodeResponse, errors.New("invalid or oversized Azure manifest"))
	}
	return manifest, nil
}

func (e azureExport) manifest(ctx context.Context, name string) (azureRun, error) {
	manifest, err := e.document(ctx, name)
	if err != nil {
		return azureRun{}, err
	}
	start, startErr := azureTime(manifest.RunInfo.StartDate)
	end, endErr := azureTime(manifest.RunInfo.EndDate)
	submitted, submittedErr := azureTime(manifest.RunInfo.SubmittedTime)
	resourceID := strings.TrimRight(e.scope.BillingScope, "/") + "/providers/Microsoft.CostManagement/exports/" + e.scope.ExportName
	if !strings.HasPrefix(name, e.monthPrefix(start)) || !strings.EqualFold(manifest.ExportConfig.ResourceID, resourceID) || !strings.EqualFold(manifest.ExportConfig.ExportName, e.scope.ExportName) ||
		!strings.EqualFold(manifest.ExportConfig.Type, "AmortizedCost") || !strings.EqualFold(manifest.DeliveryConfig.FileFormat, "Csv") ||
		!strings.EqualFold(manifest.DeliveryConfig.CompressionMode, "None") && !strings.EqualFold(manifest.DeliveryConfig.CompressionMode, "Gzip") ||
		startErr != nil || endErr != nil || submittedErr != nil || manifest.RunInfo.RunID == "" || len(manifest.RunInfo.RunID) > 256 ||
		start.Day() != 1 || end.Before(start) || end.After(start.AddDate(0, 1, 0)) || manifest.BlobCount != len(manifest.Blobs) ||
		manifest.BlobCount > azureMaxFiles || manifest.ByteCount < 0 || manifest.ByteCount > azureMaxCompressed || manifest.DataRowCount < 0 || manifest.DataRowCount > azureMaxRows {
		return azureRun{}, fail(CodeResponse, errors.New("invalid or unsupported Azure export manifest"))
	}
	account, _, _ := strings.Cut(e.scope.StorageAccount, ".")
	if uri := manifest.DeliveryConfig.ContainerURI; uri != "" && (!strings.EqualFold(path.Base(uri), account) || !strings.EqualFold(path.Base(path.Dir(uri)), "storageAccounts")) {
		return azureRun{}, fail(CodeResponse, errors.New("export storage account does not match"))
	}
	if slices.ContainsFunc(manifest.Blobs, func(blob azureBlob) bool {
		return !strings.HasPrefix(blob.BlobName, path.Dir(name)+"/") || !validAzurePath(blob.BlobName, true) || blob.ByteCount < 0 || blob.ByteCount > azureMaxCompressed || blob.DataRowCount < 0 || blob.DataRowCount > azureMaxRows
	}) {
		return azureRun{}, fail(CodeResponse, errors.New("invalid export blob"))
	}
	if err := azureBlobTotals(manifest); err != nil {
		return azureRun{}, err
	}
	return azureRun{manifest: manifest, start: start, end: end, submitted: submitted}, nil
}

func azureBlobTotals(manifest azureManifest) error {
	bytes, rows := int64(0), int64(0)
	for _, blob := range manifest.Blobs {
		bytes += blob.ByteCount
		rows += blob.DataRowCount
		if bytes > azureMaxCompressed || rows > azureMaxRows {
			return fail(CodeResponse, errors.New("export exceeds its limits"))
		}
	}
	if bytes != manifest.ByteCount || rows != manifest.DataRowCount {
		return fail(CodeResponse, errors.New("export counts do not match"))
	}
	return nil
}

func (e azureExport) read(ctx context.Context, req Cloud, run azureRun) (Days, int, error) {
	if e.totals.files+run.manifest.BlobCount > azureMaxFiles || e.totals.compressed+run.manifest.ByteCount > azureMaxCompressed || e.totals.rows+run.manifest.DataRowCount > azureMaxRows {
		return Days{}, 0, fail(CodeResponse, errBudget)
	}
	days := newDays()
	last := minTime(day(run.end), req.Today.AddDate(0, 0, -1), run.start.AddDate(0, 1, -1), day(run.submitted).AddDate(0, 0, -1))
	first := maxTime(day(run.start), req.Earliest)
	for t := first; !t.After(last); t = t.AddDate(0, 0, 1) {
		days.include(t)
	}
	lines := 0
	for _, blob := range run.manifest.Blobs {
		if err := e.blob(ctx, run, blob, days, &lines); err != nil {
			return Days{}, 0, err
		}
	}
	return days, lines, nil
}

func (e azureExport) blob(ctx context.Context, run azureRun, blob azureBlob, days Days, lines *int) error {
	e.totals.files++
	resp, err := e.container.NewBlobClient(blob.BlobName).DownloadStream(ctx, nil)
	if err != nil {
		return storageFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	limited := &io.LimitedReader{R: resp.Body, N: azureMaxCompressed - e.totals.compressed + 1}
	contents, err := azureContents(limited, run.manifest.DeliveryConfig.CompressionMode)
	if err != nil {
		e.totals.compressed = azureMaxCompressed + 1 - limited.N
		if limited.N == 0 {
			return fail(CodeResponse, errBudget)
		}
		return fail(CodeResponse, errors.New("invalid compressed export"))
	}
	defer func() { _ = contents.Close() }()
	decoded := &io.LimitedReader{R: contents, N: azureMaxExpanded - e.totals.expanded + 1}
	count, err := e.csv(decoded, days, lines, azureMaxRows-e.totals.rows)
	readBytes := azureMaxCompressed - e.totals.compressed + 1 - limited.N
	e.totals.rows += count
	e.totals.compressed += readBytes
	e.totals.expanded += azureMaxExpanded - e.totals.expanded + 1 - decoded.N
	if limited.N == 0 || decoded.N == 0 || errors.Is(err, errBudget) {
		return fail(CodeResponse, errBudget)
	}
	if timeout, ok := errors.AsType[net.Error](err); errors.Is(err, context.DeadlineExceeded) || ok && timeout.Timeout() {
		return storageFailure(ctx, err)
	}
	if err != nil || readBytes != blob.ByteCount || count != blob.DataRowCount || e.totals.compressed > azureMaxCompressed || e.totals.expanded > azureMaxExpanded || e.totals.rows > azureMaxRows {
		return fail(CodeResponse, errors.New("invalid, incomplete, or oversized export data"))
	}
	return nil
}

func azureContents(body io.Reader, compression string) (io.ReadCloser, error) {
	if strings.EqualFold(compression, "Gzip") {
		return gzip.NewReader(body)
	}
	return io.NopCloser(body), nil
}

func (e azureExport) csv(input io.Reader, days Days, lines *int, rowLimit int64) (int64, error) {
	reader := csv.NewReader(input)
	header, err := reader.Read()
	if err != nil {
		return 0, err
	}
	fields := make(map[string]int, len(header))
	for index, name := range header {
		key := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "\ufeff")))
		if _, exists := fields[key]; exists {
			return 0, errors.New("duplicate export column")
		}
		fields[key] = index
	}
	if index, ok := fields["billingcurrencycode"]; ok {
		fields["billingcurrency"] = index
	}
	if slices.ContainsFunc(azureRequiredColumns, func(name string) bool { _, ok := fields[name]; return !ok }) {
		return 0, errors.New("required export column missing")
	}
	for count := int64(0); ; count++ {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return count, nil
		}
		if count >= rowLimit && err == nil {
			return count, errBudget
		}
		if err != nil {
			return count, errors.New("invalid export row")
		}
		if err := e.add(days, lines, func(name string) string { return row[fields[name]] }); err != nil {
			return count + 1, err
		}
	}
}

func (e azureExport) add(days Days, lines *int, field func(string) string) error {
	category, subcategory := field("metercategory"), field("metersubcategory")
	if !strings.EqualFold(category, "Cognitive Services") || !strings.EqualFold(subcategory, "Azure Open AI") && !strings.EqualFold(subcategory, "Azure Open AI Reservation") ||
		len(e.scope.SubscriptionIDs) > 0 && !slices.Contains(e.scope.SubscriptionIDs, strings.ToLower(field("subscriptionid"))) ||
		strings.EqualFold(field("chargetype"), "Tax") {
		return nil
	}
	date, err := azureTime(field("date"))
	if err != nil {
		return err
	}
	if !days.has(date) {
		return nil
	}
	if field("meterid") == "" {
		return errors.New("invalid Azure meter")
	}
	amount, err := decimal.NewFromString(field("costinbillingcurrency"))
	if err != nil {
		return err
	}
	before := days.size(date)
	if err := days.add(date, fmt.Sprintf("Azure OpenAI / %s / %s", field("meterid"), field("chargetype")), field("billingcurrency"), amount); err != nil {
		return err
	}
	if days.size(date) > before {
		*lines++
		if e.totals.aggregates+*lines > azureMaxAggregates {
			return errBudget
		}
	}
	return nil
}
