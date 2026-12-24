package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type Failure string

const (
	invalidDestinationCode Failure = "invalid_destination"
	TimeoutCode            Failure = "timeout"
	NetworkCode            Failure = "network"
	http4xxCode            Failure = "http_4xx"
	http5xxCode            Failure = "http_5xx"
	smtp4xxCode            Failure = "smtp_4xx"
	smtp5xxCode            Failure = "smtp_5xx"
	credentialCode         Failure = "credential"
	redirectCode           Failure = "redirect"
	outcomeUnknownCode     Failure = "outcome_unknown"
)

type Destination struct {
	Type          DestinationType
	URL           string
	Configuration json.RawMessage
}

const configurationLimit = 4096

var errMalformedCredential = errors.New("credential must be a JSON object")

type channelSend func(ctx context.Context, s *Sender, m message) error

func DestinationConfiguration(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage(`{}`), nil
	}
	if len(raw) > configurationLimit {
		return nil, problem.Invalid("configuration", "Use a configuration object of at most 4096 bytes.")
	}
	if _, err := decodeObject(raw); err != nil {
		return nil, problem.Invalid("configuration", "Use a configuration object.")
	}
	return raw, nil
}

func requireEmptyConfig(raw json.RawMessage) error {
	var empty struct{}
	return oif.DecodeStrict(raw, &empty)
}

func (d Destination) checkEndpoint(policy *egress.Policy) error {
	switch d.Type {
	case DestinationTypeWebhook:
		_, err := checkWebhook(policy, d)
		return err
	case DestinationTypeSlack, DestinationTypeMsteams, DestinationTypeDiscord:
		_, err := checkChatOrigin(policy, d)
		return err
	case DestinationTypePagerduty:
		return checkPagerDuty(policy, d)
	case DestinationTypeEmail:
		_, err := parseEmail(policy, d)
		return err
	default:
		return errors.New("unsupported destination type")
	}
}

func (d Destination) open(policy *egress.Policy, secret []byte) (channelSend, error) {
	if d.Type == DestinationTypeWebhook {
		target, err := checkWebhook(policy, d)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, s *Sender, m message) error {
			return sendWebhook(ctx, s, target, secret, m)
		}, nil
	}
	fields, err := decodeObject(secret)
	if err != nil {
		return nil, errMalformedCredential
	}
	switch d.Type {
	case DestinationTypeSlack:
		return openChat(policy, d, fields, slackMessage)
	case DestinationTypeMsteams:
		return openChat(policy, d, fields, teamsMessage)
	case DestinationTypeDiscord:
		return openChat(policy, d, fields, discordMessage)
	case DestinationTypePagerduty:
		return openPagerDuty(policy, d, fields)
	case DestinationTypeEmail:
		return openEmail(policy, d, fields)
	default:
		return nil, errors.New("unsupported destination type")
	}
}

func checkWebhook(policy *egress.Policy, d Destination) (string, error) {
	if err := requireEmptyConfig(d.Configuration); err != nil {
		return "", err
	}
	target, err := policy.ValidateEndpoint(d.URL)
	if err != nil {
		return "", err
	}
	return target.String(), nil
}

func sendWebhook(ctx context.Context, s *Sender, target string, key []byte, m message) error {
	header := make(http.Header)
	if len(key) != 0 {
		egress.SignBody(header, key, m.body)
	}
	status, _, err := post(ctx, s.webhooks, s.webhookTimeout, target, header, m.body)
	if err != nil {
		return err
	}
	return statusError(status)
}

type sendError struct {
	code Failure
	err  error
}

func (e *sendError) Error() string { return string(e.code) }

func (e *sendError) Unwrap() error { return e.err }

func transportError(err error) error {
	if err == nil {
		return nil
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
		return &sendError{TimeoutCode, err}
	}
	if errors.Is(err, egress.ErrRedirect) {
		return &sendError{redirectCode, err}
	}
	return &sendError{NetworkCode, err}
}

type Sender struct {
	policy         egress.Policy
	webhooks       *http.Client
	channels       *http.Client
	webhookTimeout time.Duration
}

func NewSender(policy egress.Policy) *Sender {
	return NewSenderWithWebhookTimeout(policy, webhookTimeout)
}

func NewSenderWithWebhookTimeout(policy egress.Policy, timeout time.Duration) *Sender {
	effective := webhookTimeout
	if timeout > 0 {
		effective = timeout
	}
	return &Sender{
		policy:         policy,
		webhooks:       policy.Client(effective),
		channels:       policy.Client(channelTimeout),
		webhookTimeout: effective,
	}
}

func (s *Sender) send(ctx context.Context, d Destination, secret []byte, m message) error {
	send, err := d.open(&s.policy, secret)
	if err != nil {
		return &sendError{invalidDestinationCode, err}
	}
	return send(ctx, s, m)
}

func sendErrorCode(err error) Failure {
	if err == nil {
		return ""
	}
	if se, ok := errors.AsType[*sendError](err); ok {
		return se.code
	}
	return NetworkCode
}

func (typ DestinationType) RequiresSecret() bool {
	switch typ {
	case DestinationTypeSlack, DestinationTypeMsteams,
		DestinationTypeDiscord, DestinationTypePagerduty:
		return true
	}
	return false
}

func headerSafe(s string, max int) bool {
	return len(s) <= max && !strings.ContainsAny(s, "\r\n\x00")
}

func requiredTextField(fields map[string]json.RawMessage, name string, max int) (string, error) {
	var value string
	if err := json.Unmarshal(fields[name], &value); err != nil || value == "" || !headerSafe(value, max) {
		return "", fmt.Errorf("%s must be a non-empty single-line string of at most %d bytes", name, max)
	}
	return value, nil
}

const (
	channelTimeout    = 15 * time.Second
	webhookTimeout    = 5 * time.Second
	channelDrainBytes = 64 << 10
)

func post(ctx context.Context, client *http.Client, timeout time.Duration, target string, header http.Header, body []byte) (int, []byte, error) {
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(sendCtx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, &sendError{invalidDestinationCode, err}
	}
	req.Header.Set("Content-Type", "application/json")
	maps.Copy(req.Header, header)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, channelDrainBytes))
	return resp.StatusCode, answer, nil
}

func statusError(status int) error {
	if status >= 200 && status < 300 {
		return nil
	}
	if status < 500 {
		return &sendError{http4xxCode, errors.New("destination refused the request")}
	}
	return &sendError{http5xxCode, errors.New("destination failed")}
}

func (d Destination) ValidateEndpoint(policy *egress.Policy, enabled bool) error {
	if err := d.checkEndpoint(policy); err != nil {
		return problem.Invalid("destination", "The destination or its configuration is invalid.")
	}
	if enabled && d.Type.RequiresSecret() {
		return problem.Invalid("secret", "This destination type requires a credential secret object.")
	}
	return nil
}

func (d Destination) ValidateBinding(policy *egress.Policy, secret []byte) error {
	_, err := d.open(policy, secret)
	if errors.Is(err, errMalformedCredential) {
		return problem.Invalid("secret", "Use the channel credential object or null.")
	}
	if err != nil {
		return problem.Invalid("destination", "The destination, configuration or secret is invalid.")
	}
	return nil
}

func (s *Sender) SendTest(ctx context.Context, target Destination, secret []byte) Failure {
	if ctx.Err() != nil {
		return TimeoutCode
	}
	const body = `{"event":"notification.test","test":true,"message":"This is an OLP test notification."}`
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		return invalidDestinationCode
	}
	m := message{title: "OLP test notification", body: []byte(body), fields: fields, date: time.Now()}
	return sendErrorCode(s.send(ctx, target, secret, m))
}

type envelope struct {
	Version    int    `json:"version"`
	DeliveryID string `json:"delivery_id"`
	Event      Event  `json:"event"`
	RuleID     string `json:"rule_id"`
	RuleName   string `json:"rule_name"`
	DedupKey   string `json:"dedup_key"`
	Resolved   bool   `json:"resolved"`
}

type message struct {
	body     []byte
	fields   map[string]json.RawMessage
	title    string
	dedupKey string
	resolved bool
	date     time.Time
}

func newMessage(body []byte, event Event, ruleName, dedupKey string, resolved bool, date time.Time) (message, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return message{}, err
	}
	return newMessageFromFields(body, fields, event, ruleName, dedupKey, resolved, date), nil
}

func newMessageFromFields(body []byte, fields map[string]json.RawMessage, event Event, ruleName, dedupKey string, resolved bool, date time.Time) message {
	return message{
		body:     body,
		fields:   fields,
		title:    mentionSafe.Replace(messageTitle(event, ruleName)),
		dedupKey: dedupKey,
		resolved: resolved,
		date:     date,
	}
}

func messageTitle(event Event, ruleName string) string {
	if ruleName == "" {
		return string(event)
	}
	return string(event) + " — " + ruleName
}

var mentionSafe = strings.NewReplacer("@", "\uFF20", "<", "\u2039", ">", "\u203A")

func truncate(text string, max int) string {
	if utf8.RuneCountInString(text) <= max {
		return text
	}
	runes := []rune(text)
	return string(runes[:max-1]) + "…"
}

func (m message) details() string {
	raw, err := json.MarshalIndent(m.fields, "", "  ")
	if err != nil {
		return "(evidence unavailable)"
	}
	return string(raw)
}
