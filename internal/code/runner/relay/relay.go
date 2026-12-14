package relay

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	maxRequest = 24 << 20
	chunkSize  = 32 << 10
	lifetime   = 10 * time.Minute
	heartbeat  = 5 * time.Second
)

var errUnavailable = errors.New("runner relay unavailable")

type Relay struct {
	client *coordination.Client
	vault  secrets.SecretStore
}

func New(client *coordination.Client, vault secrets.SecretStore) *Relay {
	if client == nil || vault.Keys == nil {
		return nil
	}
	return &Relay{client, vault}
}

type frame struct {
	Kind   string
	Seq    int
	Status int
	Media  string
	Data   []byte
}

func mediaType(h http.Header) string {
	media, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err == nil && (media == "text/event-stream" || media == "application/json" || (strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json"))) {
		return media
	}
	return ""
}

func (r *Relay) channel(session string) string {
	return coordination.Namespace(r.vault.Installation) + "runner-relay:" + session
}

func (r *Relay) publish(ctx context.Context, channel, id string, data []byte) error {
	keys := r.vault.Keys
	sealed, err := keys.Seal(r.vault.Installation, secrets.ProviderContinuation, "runner-relay:"+channel+":"+id, data)
	if err != nil {
		return errUnavailable
	}
	msg := id + ":" + strconv.Itoa(keys.Active) + ":" + string(sealed)
	n, err := r.client.Do(ctx, "PUBLISH", channel, msg)
	if err != nil || n != int64(1) {
		return errUnavailable
	}
	return nil
}

func (r *Relay) send(ctx context.Context, channel string, f frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return errUnavailable
	}
	return r.publish(ctx, channel, "", data)
}

func (r *Relay) open(channel, msg string) (string, []byte, error) {
	id, rest, _ := strings.Cut(msg, ":")
	version, sealed, _ := strings.Cut(rest, ":")
	v, err := strconv.Atoi(version)
	if err != nil {
		return "", nil, errUnavailable
	}
	data, err := r.vault.Keys.Open(r.vault.Installation, secrets.ProviderContinuation, "runner-relay:"+channel+":"+id, v, []byte(sealed))
	return id, data, err
}

func (r *Relay) subscribe(ctx context.Context, cancel context.CancelFunc, channel string, receive func(string)) (func(), error) {
	lost, release, err := r.client.Subscribe(ctx, channel, receive)
	if err != nil {
		cancel()
		return nil, errUnavailable
	}
	stop := sync.OnceFunc(func() { cancel(); release() })
	go func() {
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case err, open := <-lost:
				if !open || err != nil {
					return
				}
			}
		}
	}()
	return stop, nil
}

func (r *Relay) Listen(parent context.Context, session string, handle func(context.Context, []byte) (*http.Response, error)) (<-chan struct{}, func(), error) {
	if uuid.Validate(session) != nil {
		return nil, nil, errUnavailable
	}
	ctx, cancel := context.WithCancel(parent)
	channel := r.channel(session)
	stop, err := r.subscribe(ctx, cancel, channel, func(msg string) {
		id, data, err := r.open(channel, msg)
		if err != nil || uuid.Validate(id) != nil {
			return
		}
		deadline, err := time.Parse(time.RFC3339Nano, string(data))
		if err != nil || !deadline.After(time.Now()) {
			return
		}
		go r.serve(ctx, channel+":"+id, deadline, handle)
	})
	return ctx.Done(), stop, err
}
