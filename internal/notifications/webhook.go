package notifications

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

func parseWebhook(policy *egress.Policy, d destination) (endpoint[signingKey], error) {
	if _, err := decodeKnownFields[struct{}](d.Configuration); err != nil {
		return nil, err
	}
	target, err := policy.ValidateEndpoint(d.URL)
	if err != nil {
		return nil, err
	}
	return webhook{url: target.String()}, nil
}

type webhook struct {
	url string
	key signingKey
}

func (w webhook) bind(_ *egress.Policy, key signingKey) (channel, error) {
	return webhook{url: w.url, key: key}, nil
}

func (w webhook) send(ctx context.Context, s *Sender, m message) error {
	header := make(http.Header)
	if len(w.key) != 0 {
		egress.SignBody(header, w.key, m.body)
	}
	status, _, err := post(ctx, s.webhooks, s.webhookTimeout, w.url, header, m.body)
	if err != nil {
		return err
	}
	return statusError(status)
}
