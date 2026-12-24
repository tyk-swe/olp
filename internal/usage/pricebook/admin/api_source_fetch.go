package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/pricing"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/signing"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

type sourceFetcher struct {
	Egress      *egress.Policy
	Catalog     *catalog.Signed
	CatalogKeys signing.Keyring
	Normalizer  pricebook.Normalizer
}

func (s *API) fetcher() sourceFetcher {
	return sourceFetcher{
		Egress:      s.Egress,
		Catalog:     s.Catalog,
		CatalogKeys: s.CatalogKeys,
		Normalizer:  s.Normalizer,
	}
}

func (s *API) fetchSource(ctx context.Context, source Source) (fetchedSource, error) {
	return s.fetcher().fetchSource(ctx, source)
}

func (s *API) fetchPriceDocument(ctx context.Context, rawURL string) (fetchedSource, error) {
	return s.fetcher().fetchPriceDocument(ctx, rawURL)
}

func (f sourceFetcher) fetchSource(ctx context.Context, source Source) (fetchedSource, error) {
	if source.Format == FormatCatalog {
		return f.fetchCatalog(ctx, source.URL)
	}
	if source.URL == nil {
		return fetchedSource{}, errors.New("stored price list source has no URL")
	}
	return f.fetchPriceDocument(ctx, *source.URL)
}

func (f sourceFetcher) fetchBounded(ctx context.Context, rawURL string, limit int64, requireJSON bool) ([]byte, error) {
	if f.Egress == nil {
		return nil, problem.Fail(503, "egress_policy_unavailable",
			"Source fetching is not configured on this installation.")
	}
	client := f.Egress.Client(sourceFetchTimeout)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, problem.Fail(422, "invalid_url", "The source URL is not permitted by egress policy.")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, problem.Fail(502, "source_fetch_failed", "The pricing source could not be fetched.")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return nil, problem.Fail(502, "source_fetch_failed", "The pricing source did not answer successfully.")
	}
	if requireJSON {
		mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" && mediaType != "text/plain" && mediaType != "application/octet-stream" {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
			return nil, problem.Fail(415, "invalid_source_document",
				"The pricing source did not return a JSON document.")
		}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, problem.Fail(502, "source_fetch_failed", "The pricing source response could not be read.")
	}
	if int64(len(body)) > limit {
		return nil, problem.Fail(413, "source_document_too_large",
			fmt.Sprintf("The pricing source document exceeds the %d byte limit.", limit))
	}
	return body, nil
}

func (f sourceFetcher) fetchPriceDocument(ctx context.Context, rawURL string) (fetchedSource, error) {
	body, err := f.fetchBounded(ctx, rawURL, maxSourceDocumentBytes, true)
	if err != nil {
		return fetchedSource{}, err
	}
	var doc sourceDocument
	if err := json.Unmarshal(body, &doc); err != nil || doc.Prices == nil {
		return fetchedSource{}, problem.Fail(422, "invalid_source_document",
			"The pricing source document is not a valid pricing catalogue.")
	}
	doc.Currency = strings.ToUpper(strings.TrimSpace(doc.Currency))
	if !pricing.ValidCurrency(doc.Currency) {
		return fetchedSource{}, problem.Fail(422, "invalid_source_document",
			"The pricing source document does not declare a valid currency.")
	}
	return f.validatedSource(doc, nil, nil)
}

// fetchCatalog reads a signed reference catalog: the one this release ships,
// or one fetched with its detached signature at the same URL plus ".sig".
// The signature must verify against the keys this build trusts before any
// price in it is read, and a catalog older than the one this release ships
// is refused.
func (f sourceFetcher) fetchCatalog(ctx context.Context, rawURL *string) (fetchedSource, error) {
	signed := f.Catalog
	if rawURL != nil {
		document, err := f.fetchBounded(ctx, *rawURL, catalog.MaxBytes, false)
		if err != nil {
			return fetchedSource{}, err
		}
		signatureAt, err := signatureURL(*rawURL)
		if err != nil {
			return fetchedSource{}, problem.Fail(422, "invalid_url", "The source URL is not permitted by egress policy.")
		}
		signature, err := f.fetchBounded(ctx, signatureAt, signing.MaxSignatureFile, false)
		if err != nil {
			return fetchedSource{}, err
		}
		signed, err = catalog.Load(document, signature, f.CatalogKeys)
		switch {
		case errors.Is(err, signing.ErrInvalidSignature) || errors.Is(err, signing.ErrUnknownKey) || errors.Is(err, signing.ErrMalformedSignature):
			return fetchedSource{}, problem.Fail(422, "catalog_signature_invalid",
				"The catalog's signature does not verify against the keys this release trusts.")
		case errors.Is(err, signing.ErrUnsupportedVersion):
			return fetchedSource{}, problem.Fail(422, "catalog_unsupported_version",
				"The catalog is in a format this release cannot read.")
		case err != nil:
			return fetchedSource{}, problem.Fail(422, "invalid_source_document", "The catalog is not a valid reference catalog.")
		}
	}
	if signed == nil {
		return fetchedSource{}, problem.Fail(503, "reference_catalog_unavailable",
			"This process holds no verified reference catalog.")
	}
	if f.Catalog != nil && signed.Catalog.PublishedAt.Before(f.Catalog.Catalog.PublishedAt) {
		return fetchedSource{}, problem.Fail(422, "catalog_outdated",
			"The catalog is older than the one this release ships.")
	}
	doc, skipped := catalogDocument(signed.Catalog, f.Normalizer)
	return f.validatedSource(doc, signed, skipped)
}

func (f sourceFetcher) validatedSource(doc sourceDocument, signed *catalog.Signed, skipped []SkippedPrice) (fetchedSource, error) {
	normalized, currency, err := pricebook.ValidatePrices(doc.Prices, f.Normalizer)
	if err != nil {
		return fetchedSource{}, err
	}
	doc.Prices = normalized
	if currency != doc.Currency {
		return fetchedSource{}, problem.Fail(422, "invalid_source_document",
			"The pricing source currency does not match its prices.")
	}
	if skipped == nil {
		skipped = []SkippedPrice{}
	}
	return fetchedSource{Document: doc, Encoded: encodeSourceDocument(doc), Catalog: signed, Skipped: skipped}, nil
}
