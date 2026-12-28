package agents

import (
	"context"
	"errors"
	"iter"
	"time"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/tyk-swe/olp/internal/agents/tasks"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
)

type Failure string

func (f Failure) Error() string { return string(f) }

const (
	ErrInvalidParameters            Failure = "Invalid parameters"
	ErrTaskNotFound                 Failure = "Task not found"
	ErrTaskNotCancelable            Failure = "Task not cancelable"
	ErrPushNotificationNotSupported Failure = "Push notification not supported"
	ErrUnsupportedOperation         Failure = "Unsupported operation"
	ErrUnsupportedContentType       Failure = "Unsupported content type"
	ErrInvalidAgentResponse         Failure = "Invalid agent response"
	ErrExtendedCardNotConfigured    Failure = "Extended card not configured"
	ErrExtensionSupportRequired     Failure = "Extension support required"
	ErrVersionNotSupported          Failure = "Version not supported"
	ErrUnboundedWork                Failure = "A finite budget requires a declared remote work bound"
	ErrRevoked                      Failure = "Authorization revoked"
	ErrCredential                   Failure = "Agent credential unavailable"
	ErrInternal                     Failure = "Internal error"
	ErrStreaming                    Failure = "Streaming unavailable"
	ErrInvalidStream                Failure = "Invalid upstream stream"
	ErrStreamSize                   Failure = "stream event exceeds one MiB"
)

type TaskStore interface {
	Find(context.Context, authority.Authority, string, string) (tasks.Task, error)
	Prepare(context.Context, tasks.SendIntent) (tasks.Dispatch, error)
	RecordState(context.Context, string, tasks.State) error
}

type Peer interface {
	Send(context.Context, *protocol.SendMessageRequest, string) (protocol.SendMessageResult, error)
	Stream(context.Context, *protocol.SendMessageRequest, string) iter.Seq2[protocol.Event, error]
	Get(context.Context, *protocol.GetTaskRequest) (*protocol.Task, error)
	Cancel(context.Context, *protocol.CancelTaskRequest) (*protocol.Task, error)
	Subscribe(context.Context, *protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error]
	Streaming() bool
	Close()
}
type Peers interface {
	Open(context.Context, agent.Definition, []byte, bool) (Peer, error)
}
type Grants interface {
	AgentBinding(authority.Authority, string, agent.Definition) (string, error)
	ResolveAgent(context.Context, authority.Authority, string, agent.Definition) ([]byte, string, error)
	ResolveAgentEntra(context.Context, authority.Authority, string, agent.Definition, workload.UserAssertion) ([]byte, string, error)
	ResolveAgentTask(context.Context, string, string, string, string, agent.Definition) ([]byte, error)
}
type EntraVerifier interface {
	VerifyEntraUser(context.Context, string, authority.Authority, string, string) (workload.UserAssertion, error)
}
type Options struct {
	Tasks  TaskStore
	Peers  Peers
	Grants Grants
	Entra  EntraVerifier
}
type Executor struct {
	tasks  TaskStore
	peers  Peers
	grants Grants
	entra  EntraVerifier
}

func New(options Options) *Executor {
	return &Executor{tasks: options.Tasks, peers: options.Peers, grants: options.Grants, entra: options.Entra}
}

type Call struct {
	Authority      authority.Authority
	Publication    agent.Revision
	Revisions      []agent.Revision
	LookupRevision func(revisionID string) (agent.Revision, bool)
	ReleaseID      string
	Version        string
	Revalidate     func(context.Context, agent.Revision) bool
}

func (c Call) authorized(ctx context.Context, revision agent.Revision) bool {
	return c.Revalidate != nil && c.Revalidate(ctx, revision)
}
func (c Call) context(parent context.Context, revision agent.Revision) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !c.authorized(ctx, revision) {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}
func upstreamError(err error) error {
	switch {
	case errors.Is(err, protocol.ErrInvalidParams):
		return ErrInvalidParameters
	case errors.Is(err, protocol.ErrTaskNotFound):
		return ErrTaskNotFound
	case errors.Is(err, protocol.ErrTaskNotCancelable):
		return ErrTaskNotCancelable
	case errors.Is(err, protocol.ErrPushNotificationNotSupported):
		return ErrPushNotificationNotSupported
	case errors.Is(err, protocol.ErrUnsupportedOperation):
		return ErrUnsupportedOperation
	case errors.Is(err, protocol.ErrUnsupportedContentType):
		return ErrUnsupportedContentType
	case errors.Is(err, protocol.ErrInvalidAgentResponse):
		return ErrInvalidAgentResponse
	case errors.Is(err, protocol.ErrExtendedCardNotConfigured):
		return ErrExtendedCardNotConfigured
	case errors.Is(err, protocol.ErrExtensionSupportRequired):
		return ErrExtensionSupportRequired
	case errors.Is(err, protocol.ErrVersionNotSupported):
		return ErrVersionNotSupported
	default:
		return ErrInternal
	}
}
func executionError(err error) error {
	if errors.Is(err, ErrStreamSize) {
		return ErrStreamSize
	}
	if errors.Is(err, ErrInvalidStream) {
		return ErrInvalidStream
	}
	return upstreamError(err)
}
