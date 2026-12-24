package cloud

import (
	"container/list"
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	cloudauth "cloud.google.com/go/auth"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"golang.org/x/sync/singleflight"
)

var ErrUnavailable = connectors.ErrAuthentication
var ErrRejected = connectors.ErrCredentialRejected

const (
	Timeout      = 10 * time.Second
	earlyRefresh = 30 * time.Second
	cacheLimit   = 256
)

type Key [32]byte

type Credential struct {
	secret []byte
	stored bool
}

func Ambient() Credential { return Credential{} }

func Stored(secret []byte) Credential { return Credential{secret: secret, stored: true} }

type Dependencies struct {
	Getenv          func(string) string
	Metadata        http.RoundTripper
	Public          http.RoundTripper
	IAMEndpoint     string
	AzureCredential func(Credential) (azcore.TokenCredential, error)
}

type Source struct {
	getenv            func(string) string
	metadata          *http.Client
	public            *http.Client
	iamEndpoint       string
	azureCredential   func(Credential) (azcore.TokenCredential, error)
	applicationOnce   sync.Once
	application       chan detected
	googleCreds       cache[*cloudauth.Credentials]
	googleTokens      cache[*cloudauth.Token]
	azureCredentials  cache[azcore.TokenCredential]
	azureTokens       cache[azcore.AccessToken]
	awsProviders      cache[aws.CredentialsProvider]
	ibmTokens         cache[ibmToken]
	googleCredFlight  singleflight.Group
	googleTokenFlight singleflight.Group
	azureCredFlight   singleflight.Group
	azureTokenFlight  singleflight.Group
	awsProviderFlight singleflight.Group
	ibmTokenFlight    singleflight.Group
}

func NewSource(d Dependencies) *Source {
	return &Source{
		getenv: d.Getenv, metadata: client(d.Metadata), public: client(d.Public),
		iamEndpoint: d.IAMEndpoint, azureCredential: d.AzureCredential,
	}
}

func client(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport:     transport,
		Timeout:       Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return egress.ErrRedirect },
	}
}

func doFlight[T any](ctx context.Context, group *singleflight.Group, key Key, fn func(context.Context) (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, ErrUnavailable
	}
	ch := group.DoChan(string(key[:]), func() (any, error) {
		flightCtx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		return fn(flightCtx)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			var zero T
			return zero, res.Err
		}
		value, ok := res.Val.(T)
		if !ok {
			var zero T
			return zero, ErrUnavailable
		}
		return value, nil
	case <-ctx.Done():
		var zero T
		return zero, ErrUnavailable
	}
}

type cacheEntry[V any] struct {
	key   Key
	value V
}

type cache[V any] struct {
	mu      sync.Mutex
	order   *list.List
	entries map[Key]*list.Element
}

func (c *cache[V]) get(key Key) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		var zero V
		return zero, false
	}
	elem, ok := c.entries[key]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(elem)
	entry, ok := elem.Value.(*cacheEntry[V])
	if !ok {
		var zero V
		return zero, false
	}
	return entry.value, true
}

func (c *cache[V]) put(key Key, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.order = list.New()
		c.entries = make(map[Key]*list.Element, cacheLimit)
	}
	if elem, ok := c.entries[key]; ok {
		if entry, ok := elem.Value.(*cacheEntry[V]); ok {
			entry.value = value
		}
		c.order.MoveToFront(elem)
		return
	}
	for len(c.entries) >= cacheLimit {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		if entry, ok := oldest.Value.(*cacheEntry[V]); ok {
			delete(c.entries, entry.key)
		}
	}
	c.entries[key] = c.order.PushFront(&cacheEntry[V]{key: key, value: value})
}

func exchangeFailure(err error) error {
	status := 0
	if e, ok := errors.AsType[*cloudauth.Error](err); ok && e.Response != nil {
		status = e.Response.StatusCode
	} else if e, ok := errors.AsType[*azidentity.AuthenticationFailedError](err); ok && e.RawResponse != nil {
		status = e.RawResponse.StatusCode
	} else if e, ok := errors.AsType[interface {
		error
		HTTPStatusCode() int
	}](err); ok {
		status = e.HTTPStatusCode()
	}
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests {
		return ErrRejected
	}
	return ErrUnavailable
}

func printable(s string, shortest, longest int) bool {
	if len(s) < shortest || len(s) > longest {
		return false
	}
	for _, c := range s {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}
