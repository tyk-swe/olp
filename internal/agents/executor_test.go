package agents_test

import (
	"context"
	"errors"
	"iter"
	"slices"
	"sync"
	"testing"
	"time"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/agents/tasks"
	"github.com/tyk-swe/olp/internal/domain/agent"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
)

type dispatchFixture struct {
	marked, aborted, unknown, finished chan struct{}
	settled                            chan tasks.Outcome
	markErr, settleErr                 error
}

func newDispatch() *dispatchFixture {
	return &dispatchFixture{marked: make(chan struct{}, 4), aborted: make(chan struct{}, 4), unknown: make(chan struct{}, 4), finished: make(chan struct{}, 4), settled: make(chan tasks.Outcome, 4)}
}
func (d *dispatchFixture) Capability() string { return "task-capability" }
func (d *dispatchFixture) MarkDispatched(context.Context) error {
	d.marked <- struct{}{}
	return d.markErr
}
func (d *dispatchFixture) Settle(_ context.Context, outcome tasks.Outcome) (string, error) {
	d.settled <- outcome
	if outcome.UpstreamID == "" {
		return "", d.settleErr
	}
	return "public-task", d.settleErr
}
func (d *dispatchFixture) Abort(context.Context)   { d.aborted <- struct{}{} }
func (d *dispatchFixture) Unknown(context.Context) { d.unknown <- struct{}{} }
func (d *dispatchFixture) Finish(context.Context)  { d.finished <- struct{}{} }

type taskFixture struct {
	dispatch   tasks.Dispatch
	prepareErr error
	recordErr  error
	owned      tasks.Task
	owner      string
	intents    chan tasks.SendIntent
	states     chan tasks.State
}

func (s taskFixture) Find(_ context.Context, authority keyauthority.Authority, _, id string) (tasks.Task, error) {
	if authority.ID != s.owner || id != s.owned.ID {
		return tasks.Task{}, tasks.ErrNotFound
	}
	return s.owned, nil
}
func (s taskFixture) Prepare(_ context.Context, intent tasks.SendIntent) (tasks.Dispatch, error) {
	s.intents <- intent
	return s.dispatch, s.prepareErr
}
func (s taskFixture) RecordState(_ context.Context, _ string, state tasks.State) error {
	s.states <- state
	return s.recordErr
}

type peerFixture struct {
	agents.Peer
	result       protocol.SendMessageResult
	err          error
	sends        chan protocol.SendMessageRequest
	get          func(*protocol.GetTaskRequest) (*protocol.Task, error)
	cancel       func(*protocol.CancelTaskRequest) (*protocol.Task, error)
	stream       iter.Seq2[protocol.Event, error]
	subscribe    iter.Seq2[protocol.Event, error]
	nonStreaming bool
}

func (p peerFixture) Send(_ context.Context, request *protocol.SendMessageRequest, capability string) (protocol.SendMessageResult, error) {
	p.sends <- *request
	if capability != "task-capability" {
		return nil, errors.New("dispatch capability missing")
	}
	return p.result, p.err
}
func (p peerFixture) Stream(ctx context.Context, request *protocol.SendMessageRequest, capability string) iter.Seq2[protocol.Event, error] {
	if p.stream != nil {
		return p.stream
	}
	return func(yield func(protocol.Event, error) bool) {
		result, err := p.Send(ctx, request, capability)
		yield(result, err)
	}
}
func (p peerFixture) Get(_ context.Context, request *protocol.GetTaskRequest) (*protocol.Task, error) {
	return p.get(request)
}
func (p peerFixture) Cancel(_ context.Context, request *protocol.CancelTaskRequest) (*protocol.Task, error) {
	return p.cancel(request)
}
func (p peerFixture) Subscribe(_ context.Context, _ *protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error] {
	if p.subscribe != nil {
		return p.subscribe
	}
	return func(func(protocol.Event, error) bool) {}
}
func (p peerFixture) Streaming() bool { return !p.nonStreaming }
func (p peerFixture) Close()          {}

type peerFactory struct {
	peer    agents.Peer
	opened  chan agent.Definition
	openErr error
}

func (p peerFactory) Open(_ context.Context, definition agent.Definition, _ []byte, _ bool) (agents.Peer, error) {
	if p.opened != nil {
		p.opened <- definition
	}
	if p.openErr != nil {
		return nil, p.openErr
	}
	return p.peer, nil
}
func fixtureCall() agents.Call {
	project := "project"
	revision := agent.Revision{ID: "revision", PublicationID: "publication", ProjectID: project, Definition: agent.Draft{ProjectID: project, Agent: &agent.Definition{Protocol: "a2a-1.0.0", Endpoint: "https://agent.example"}}}
	return agents.Call{Authority: keyauthority.Authority{ID: "owner", ProjectID: &project}, Publication: revision, Revisions: []agent.Revision{revision}, ReleaseID: "release", Version: "a2a-1.0.0", Revalidate: func(context.Context, agent.Revision) bool { return true }}
}
func fixtureMessage() protocol.SendMessageRequest {
	return protocol.SendMessageRequest{Message: &protocol.Message{ID: "message", Role: protocol.MessageRoleUser, Parts: protocol.ContentParts{protocol.NewTextPart("hello")}}}
}
func remoteTask() *protocol.Task {
	return &protocol.Task{ID: "remote-task", ContextID: "remote-context", Status: protocol.TaskStatus{State: protocol.TaskStateWorking}}
}
func TestSendDispatchOutcomes(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		for _, test := range []struct {
			name                                      string
			prepareErr, markErr, remoteErr, settleErr error
			sent, settled, aborted, unknown           int
		}{
			{name: "accepted", sent: 1, settled: 1},
			{name: "admission refused", prepareErr: tasks.ErrTaskLimit},
			{name: "dispatch fence refused", markErr: errors.New("not ready"), aborted: 1},
			{name: "acceptance unknown", remoteErr: errors.New("connection lost"), sent: 1, unknown: 1},
			{name: "settlement unavailable", settleErr: errors.New("database unavailable"), sent: 1, settled: 1, unknown: 1},
		} {
			t.Run(test.name+map[bool]string{true: " stream", false: " unary"}[streaming], func(t *testing.T) {
				dispatch := newDispatch()
				dispatch.markErr, dispatch.settleErr = test.markErr, test.settleErr
				store := taskFixture{dispatch: dispatch, prepareErr: test.prepareErr, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
				sends := make(chan protocol.SendMessageRequest, 4)
				peer := peerFixture{result: remoteTask(), err: test.remoteErr, sends: sends}
				executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer, opened: make(chan agent.Definition, 4)}})
				call := fixtureCall()
				result, err := func() (protocol.Event, error) {
					if !streaming {
						return executor.Send(t.Context(), call, fixtureMessage())
					}
					next, stop := iter.Pull2(executor.SendStream(t.Context(), call, fixtureMessage()))
					defer stop()
					event, err, ok := next()
					if !ok {
						t.Fatal("stream returned no outcome")
					}
					return event, err
				}()
				if test.name == "accepted" {
					if err != nil || result == nil || result.TaskInfo().TaskID != "public-task" || result.TaskInfo().ContextID != "public-task" {
						t.Fatalf("accepted task was not exposed with public identifiers: %v, %v", result, err)
					}
				} else if err == nil || result != nil {
					t.Fatal("failed dispatch exposed a successful result")
				}
				if len(sends) != test.sent || len(dispatch.settled) != test.settled || len(dispatch.aborted) != test.aborted || len(dispatch.unknown) != test.unknown {
					t.Fatalf("unexpected dispatch outcome: sends=%d settled=%d refunded=%d unknown=%d", len(sends), len(dispatch.settled), len(dispatch.aborted), len(dispatch.unknown))
				}
				if len(dispatch.finished) != test.sent {
					t.Fatal("dispatched request retained its rate lease")
				}
			})
		}
	}
}
func TestContinuationUsesOwnedPinnedRevision(t *testing.T) {
	call := fixtureCall()
	dispatch := newDispatch()
	store := taskFixture{dispatch: dispatch, owner: call.Authority.ID, owned: tasks.Task{ID: "public-task", UpstreamID: "remote-task", ContextID: "remote-context", RevisionID: call.Publication.ID}, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
	sends, opened := make(chan protocol.SendMessageRequest, 4), make(chan agent.Definition, 4)
	executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peerFixture{result: remoteTask(), sends: sends}, opened: opened}})
	request := protocol.SendMessageRequest{Message: &protocol.Message{ID: "continuation", Role: protocol.MessageRoleUser, TaskID: "public-task", ContextID: "public-task", Parts: fixtureMessage().Message.Parts}}
	current := agent.Revision{ID: "new-revision", PublicationID: call.Publication.PublicationID, ProjectID: call.Publication.ProjectID, Definition: agent.Draft{Agent: &agent.Definition{Protocol: call.Version, Endpoint: "https://changed.example"}}}
	updated := agents.Call{Authority: call.Authority, Publication: current, Revisions: call.Revisions, Version: call.Version, ReleaseID: call.ReleaseID, Revalidate: call.Revalidate}
	if _, err := executor.Send(t.Context(), updated, request); err != nil {
		t.Fatal(err)
	}
	sent := <-sends
	if sent.Message.TaskID != protocol.TaskID(store.owned.UpstreamID) || sent.Message.ContextID != store.owned.ContextID || (<-opened).Endpoint != call.Publication.Definition.Agent.Endpoint {
		t.Fatal("continuation lost its original task identity or pinned endpoint")
	}
	if request.Message.TaskID != "public-task" || request.Message.ContextID != "public-task" {
		t.Fatal("send changed caller-owned request")
	}
	foreign := agents.Call{Authority: keyauthority.Authority{ID: "another-owner", ProjectID: call.Authority.ProjectID}, Publication: current, Revisions: call.Revisions, Version: call.Version, Revalidate: call.Revalidate}
	if _, err := executor.Send(t.Context(), foreign, request); !errors.Is(err, agents.ErrTaskNotFound) {
		t.Fatalf("foreign task was accepted: %v", err)
	}
	if len(sends) != 0 {
		t.Fatal("foreign continuation reached the peer")
	}
}

func TestContinuationUsesLookupRevisionCallback(t *testing.T) {
	call := fixtureCall()
	dispatch := newDispatch()
	store := taskFixture{dispatch: dispatch, owner: call.Authority.ID, owned: tasks.Task{ID: "public-task", UpstreamID: "remote-task", ContextID: "remote-context", RevisionID: call.Publication.ID}, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
	sends, opened := make(chan protocol.SendMessageRequest, 4), make(chan agent.Definition, 4)
	executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peerFixture{result: remoteTask(), sends: sends}, opened: opened}})
	request := protocol.SendMessageRequest{Message: &protocol.Message{ID: "continuation", Role: protocol.MessageRoleUser, TaskID: "public-task", ContextID: "public-task", Parts: fixtureMessage().Message.Parts}}
	current := agent.Revision{ID: "new-revision", PublicationID: call.Publication.PublicationID, ProjectID: call.Publication.ProjectID, Definition: agent.Draft{Agent: &agent.Definition{Protocol: call.Version, Endpoint: "https://changed.example"}}}
	lookups := 0
	updated := agents.Call{
		Authority:   call.Authority,
		Publication: current,
		LookupRevision: func(revisionID string) (agent.Revision, bool) {
			lookups++
			if revisionID == call.Publication.ID {
				return call.Publication, true
			}
			return agent.Revision{}, false
		},
		Version:    call.Version,
		ReleaseID:  call.ReleaseID,
		Revalidate: call.Revalidate,
	}
	if _, err := executor.Send(t.Context(), updated, request); err != nil {
		t.Fatal(err)
	}
	if lookups != 1 {
		t.Fatalf("LookupRevision called %d times, want 1", lookups)
	}
	if (<-opened).Endpoint != call.Publication.Definition.Agent.Endpoint {
		t.Fatal("continuation via LookupRevision lost its pinned endpoint")
	}
}

func drainStates(states <-chan tasks.State) []tasks.State {
	var recorded []tasks.State
	for {
		select {
		case state := <-states:
			recorded = append(recorded, state)
		default:
			return recorded
		}
	}
}

func TestCancelReconcilesAndDefersUnknown(t *testing.T) {
	call := fixtureCall()
	owned := tasks.Task{
		ID:         "public-task",
		UpstreamID: "remote-task",
		ContextID:  "remote-context",
		RevisionID: call.Publication.ID,
	}

	for _, tc := range []struct {
		name       string
		recordErr  error
		cancel     func(*protocol.CancelTaskRequest) (*protocol.Task, error)
		get        func(*protocol.GetTaskRequest) (*protocol.Task, error)
		wantErr    error
		wantTaskID protocol.TaskID
		wantStates []tasks.State
	}{
		{
			name: "succeeds without recording unknown",
			cancel: func(req *protocol.CancelTaskRequest) (*protocol.Task, error) {
				if req.ID != "remote-task" {
					t.Errorf("cancel upstream ID = %q, want remote-task", req.ID)
				}
				return &protocol.Task{ID: "remote-task", ContextID: "remote-context", Status: protocol.TaskStatus{State: protocol.TaskStateCanceled}}, nil
			},
			wantTaskID: "public-task",
			wantStates: []tasks.State{tasks.Canceled},
		},
		{
			name: "not cancelable reconciles terminal state and returns ErrTaskNotCancelable",
			cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
				return nil, protocol.ErrTaskNotCancelable
			},
			get: func(req *protocol.GetTaskRequest) (*protocol.Task, error) {
				if req.ID != "remote-task" || req.HistoryLength == nil || *req.HistoryLength != 0 {
					t.Errorf("unexpected reconciliation get request: %+v", req)
				}
				return &protocol.Task{ID: "remote-task", ContextID: "remote-context", Status: protocol.TaskStatus{State: protocol.TaskStateCompleted}}, nil
			},
			wantErr:    agents.ErrTaskNotCancelable,
			wantStates: []tasks.State{tasks.Completed},
		},
		{
			name: "not cancelable returns ErrTaskNotCancelable even if reconciliation get fails",
			cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
				return nil, protocol.ErrTaskNotCancelable
			},
			get: func(*protocol.GetTaskRequest) (*protocol.Task, error) {
				return nil, errors.New("upstream unavailable")
			},
			wantErr:    agents.ErrTaskNotCancelable,
			wantStates: nil,
		},
		{
			name:      "not cancelable returns ErrTaskNotCancelable even if state persistence fails",
			recordErr: errors.New("database unavailable"),
			cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
				return nil, protocol.ErrTaskNotCancelable
			},
			get: func(*protocol.GetTaskRequest) (*protocol.Task, error) {
				return &protocol.Task{ID: "remote-task", ContextID: "remote-context", Status: protocol.TaskStatus{State: protocol.TaskStateFailed}}, nil
			},
			wantErr:    agents.ErrTaskNotCancelable,
			wantStates: []tasks.State{tasks.Failed},
		},
		{
			name: "transport error records unknown and returns ErrInternal",
			cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
				return nil, errors.New("connection reset")
			},
			wantErr:    agents.ErrInternal,
			wantStates: []tasks.State{tasks.Unknown},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := taskFixture{
				owner:     call.Authority.ID,
				owned:     owned,
				recordErr: tc.recordErr,
				intents:   make(chan tasks.SendIntent, 4),
				states:    make(chan tasks.State, 4),
			}
			peer := peerFixture{
				cancel: tc.cancel,
				get:    tc.get,
			}
			executor := agents.New(agents.Options{
				Tasks: store,
				Peers: peerFactory{peer: peer, opened: make(chan agent.Definition, 4)},
			})

			result, err := executor.Cancel(t.Context(), call, protocol.CancelTaskRequest{ID: "public-task"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Cancel error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil {
				if result == nil || result.ID != tc.wantTaskID {
					t.Fatalf("Cancel result = %+v, want ID %q", result, tc.wantTaskID)
				}
			} else if result != nil {
				t.Fatalf("Cancel returned unexpected task %+v on error", result)
			}
			if got := drainStates(store.states); !slices.Equal(got, tc.wantStates) {
				t.Fatalf("recorded states = %v, want %v", got, tc.wantStates)
			}
		})
	}
}

type monitorTasksFixture struct {
	mu     sync.Mutex
	task   tasks.Remote
	served bool
}

func (m *monitorTasksFixture) Horizon(context.Context) (string, error) { return m.task.ID, nil }

func (m *monitorTasksFixture) Page(context.Context, string, string) ([]tasks.Remote, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.served {
		return nil, nil
	}
	m.served = true
	return []tasks.Remote{m.task}, nil
}

func (m *monitorTasksFixture) Claim(context.Context, string) (bool, error) { return true, nil }

type monitorDeniedAuthority struct{}

func (monitorDeniedAuthority) AuthorizeAgentTask(string, string, string, string, string, *time.Time) error {
	return errors.New("revoked")
}

func (monitorDeniedAuthority) AuthorizeDelegatedAgentTask(context.Context, string, string, string, string) error {
	return errors.New("revoked")
}

func TestMonitorCancelPreservesPreCallFenceAndTerminalCheck(t *testing.T) {
	remote := tasks.Remote{
		ID:         "public-task",
		UpstreamID: "remote-task",
		ProjectID:  "project",
		Deadline:   time.Now().Add(time.Minute),
		Definition: agent.Draft{
			ProjectID: "project",
			Agent:     &agent.Definition{Protocol: "a2a-1.0.0", Endpoint: "https://agent.example"},
		},
	}

	for _, tc := range []struct {
		name        string
		remoteState protocol.TaskState
		wantStates  []tasks.State
	}{
		{
			name:        "reconciles terminal state after unknown fence",
			remoteState: protocol.TaskStateCompleted,
			wantStates:  []tasks.State{tasks.Unknown, tasks.Completed},
		},
		{
			name:        "keeps unknown when remote state is still active",
			remoteState: protocol.TaskStateWorking,
			wantStates:  []tasks.State{tasks.Unknown, tasks.Unknown},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			states := make(chan tasks.State, 4)
			store := taskFixture{states: states}
			peer := peerFixture{
				cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
					return nil, protocol.ErrTaskNotCancelable
				},
				get: func(*protocol.GetTaskRequest) (*protocol.Task, error) {
					return &protocol.Task{
						ID:     "remote-task",
						Status: protocol.TaskStatus{State: tc.remoteState},
					}, nil
				},
			}
			ops := agents.NewTaskOperations(store, peerFactory{peer: peer, opened: make(chan agent.Definition, 4)}, nil)
			monitor := agents.NewMonitor(&monitorTasksFixture{task: remote}, ops, monitorDeniedAuthority{}, nil)

			done := make(chan struct{})
			go func() {
				defer close(done)
				monitor.Run(ctx)
			}()

			var got []tasks.State
			for range len(tc.wantStates) {
				select {
				case state := <-states:
					got = append(got, state)
				case <-time.After(5 * time.Second):
					t.Fatalf("timed out waiting for recorded states; got %v, want %v", got, tc.wantStates)
				}
			}
			cancel()
			<-done

			if extra := drainStates(states); len(extra) > 0 {
				got = append(got, extra...)
			}
			if !slices.Equal(got, tc.wantStates) {
				t.Fatalf("recorded states = %v, want %v", got, tc.wantStates)
			}
		})
	}
}

func TestSendPeerOpenAndStreamingCapabilityErrors(t *testing.T) {
	for _, tc := range []struct {
		name         string
		streaming    bool
		openErr      error
		nonStreaming bool
		wantErr      error
	}{
		{
			name:      "streaming peer open transport error returns ErrInternal",
			streaming: true,
			openErr:   errors.New("card changed: https://internal.example"),
			wantErr:   agents.ErrInternal,
		},
		{
			name:      "unary peer open transport error returns ErrInternal",
			streaming: false,
			openErr:   errors.New("dial tcp timeout"),
			wantErr:   agents.ErrInternal,
		},
		{
			name:      "streaming peer open credential error returns ErrCredential",
			streaming: true,
			openErr:   agents.ErrCredential,
			wantErr:   agents.ErrCredential,
		},
		{
			name:      "unary peer open credential error returns ErrCredential",
			streaming: false,
			openErr:   agents.ErrCredential,
			wantErr:   agents.ErrCredential,
		},
		{
			name:         "streaming unsupported by peer returns ErrStreaming",
			streaming:    true,
			nonStreaming: true,
			wantErr:      agents.ErrStreaming,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatch := newDispatch()
			store := taskFixture{dispatch: dispatch, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{nonStreaming: tc.nonStreaming, sends: make(chan protocol.SendMessageRequest, 4)}
			executor := agents.New(agents.Options{
				Tasks: store,
				Peers: peerFactory{peer: peer, openErr: tc.openErr},
			})
			call := fixtureCall()
			var err error
			if tc.streaming {
				for _, eventErr := range executor.SendStream(t.Context(), call, fixtureMessage()) {
					err = eventErr
					break
				}
			} else {
				_, err = executor.Send(t.Context(), call, fixtureMessage())
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestUpstreamProtocolErrorMapping(t *testing.T) {
	wrapUpstream := func(sentinel error) error {
		upstream := protocol.NewError(sentinel, "raw upstream secret remote-task-999").
			WithDetails(map[string]any{"internal_task": "remote-task-999"})
		upstream.ServiceParams = map[string][]string{"x-internal-secret": {"top-secret"}}
		return upstream
	}

	cases := []struct {
		name        string
		upstreamErr error
		wantErr     agents.Failure
	}{
		{name: "task not found", upstreamErr: wrapUpstream(protocol.ErrTaskNotFound), wantErr: agents.ErrTaskNotFound},
		{name: "invalid params", upstreamErr: wrapUpstream(protocol.ErrInvalidParams), wantErr: agents.ErrInvalidParameters},
		{name: "unsupported operation", upstreamErr: wrapUpstream(protocol.ErrUnsupportedOperation), wantErr: agents.ErrUnsupportedOperation},
		{name: "unsupported content type", upstreamErr: wrapUpstream(protocol.ErrUnsupportedContentType), wantErr: agents.ErrUnsupportedContentType},
		{name: "invalid agent response", upstreamErr: wrapUpstream(protocol.ErrInvalidAgentResponse), wantErr: agents.ErrInvalidAgentResponse},
		{name: "extended card not configured", upstreamErr: wrapUpstream(protocol.ErrExtendedCardNotConfigured), wantErr: agents.ErrExtendedCardNotConfigured},
		{name: "push notification not supported", upstreamErr: wrapUpstream(protocol.ErrPushNotificationNotSupported), wantErr: agents.ErrPushNotificationNotSupported},
		{name: "extension support required", upstreamErr: wrapUpstream(protocol.ErrExtensionSupportRequired), wantErr: agents.ErrExtensionSupportRequired},
		{name: "version not supported", upstreamErr: wrapUpstream(protocol.ErrVersionNotSupported), wantErr: agents.ErrVersionNotSupported},
		{name: "unauthenticated collapses to internal", upstreamErr: wrapUpstream(protocol.ErrUnauthenticated), wantErr: agents.ErrInternal},
		{name: "unauthorized collapses to internal", upstreamErr: wrapUpstream(protocol.ErrUnauthorized), wantErr: agents.ErrInternal},
		{name: "transport error collapses to internal", upstreamErr: errors.New("raw dial error remote-task-999"), wantErr: agents.ErrInternal},
	}

	call := fixtureCall()
	owned := tasks.Task{
		ID:         "public-task",
		UpstreamID: "remote-task",
		ContextID:  "remote-context",
		RevisionID: call.Publication.ID,
	}

	assertSanitized := func(t *testing.T, got error, want agents.Failure) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatalf("error = %v, want %v", got, want)
		}
		if got.Error() != want.Error() {
			t.Fatalf("error string = %q, want fixed sentinel %q", got.Error(), want.Error())
		}
	}

	for _, tc := range cases {
		t.Run("Send/"+tc.name, func(t *testing.T) {
			store := taskFixture{dispatch: newDispatch(), intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{err: tc.upstreamErr, sends: make(chan protocol.SendMessageRequest, 4)}
			executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer}})
			_, err := executor.Send(t.Context(), call, fixtureMessage())
			assertSanitized(t, err, tc.wantErr)
		})

		t.Run("SendStream_initial/"+tc.name, func(t *testing.T) {
			store := taskFixture{dispatch: newDispatch(), intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{
				stream: func(yield func(protocol.Event, error) bool) {
					yield(nil, tc.upstreamErr)
				},
			}
			executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer}})
			var err error
			for _, eventErr := range executor.SendStream(t.Context(), call, fixtureMessage()) {
				err = eventErr
			}
			assertSanitized(t, err, tc.wantErr)
		})

		t.Run("SendStream_midstream/"+tc.name, func(t *testing.T) {
			store := taskFixture{dispatch: newDispatch(), intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{
				stream: func(yield func(protocol.Event, error) bool) {
					if !yield(remoteTask(), nil) {
						return
					}
					yield(nil, tc.upstreamErr)
				},
			}
			executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer}})
			var gotErr error
			events := 0
			for event, eventErr := range executor.SendStream(t.Context(), call, fixtureMessage()) {
				if event != nil {
					events++
				}
				if eventErr != nil {
					gotErr = eventErr
				}
			}
			if events != 1 {
				t.Fatalf("events = %d, want 1", events)
			}
			assertSanitized(t, gotErr, tc.wantErr)
		})

		t.Run("Get/"+tc.name, func(t *testing.T) {
			store := taskFixture{owner: call.Authority.ID, owned: owned, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{
				get: func(*protocol.GetTaskRequest) (*protocol.Task, error) {
					return nil, tc.upstreamErr
				},
			}
			executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer}})
			_, err := executor.Get(t.Context(), call, protocol.GetTaskRequest{ID: "public-task"})
			assertSanitized(t, err, tc.wantErr)
		})

		t.Run("Cancel/"+tc.name, func(t *testing.T) {
			store := taskFixture{owner: call.Authority.ID, owned: owned, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{
				cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
					return nil, tc.upstreamErr
				},
			}
			executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer}})
			_, err := executor.Cancel(t.Context(), call, protocol.CancelTaskRequest{ID: "public-task"})
			assertSanitized(t, err, tc.wantErr)
			if got := drainStates(store.states); !slices.Equal(got, []tasks.State{tasks.Unknown}) {
				t.Fatalf("recorded states = %v, want [Unknown]", got)
			}
		})

		t.Run("Subscribe_initial/"+tc.name, func(t *testing.T) {
			store := taskFixture{owner: call.Authority.ID, owned: owned, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{
				subscribe: func(yield func(protocol.Event, error) bool) {
					yield(nil, tc.upstreamErr)
				},
			}
			executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer}})
			var gotErr error
			for _, eventErr := range executor.Subscribe(t.Context(), call, protocol.SubscribeToTaskRequest{ID: "public-task"}) {
				gotErr = eventErr
			}
			assertSanitized(t, gotErr, tc.wantErr)
		})

		t.Run("Subscribe_midstream/"+tc.name, func(t *testing.T) {
			store := taskFixture{owner: call.Authority.ID, owned: owned, intents: make(chan tasks.SendIntent, 4), states: make(chan tasks.State, 4)}
			peer := peerFixture{
				subscribe: func(yield func(protocol.Event, error) bool) {
					if !yield(remoteTask(), nil) {
						return
					}
					yield(nil, tc.upstreamErr)
				},
			}
			executor := agents.New(agents.Options{Tasks: store, Peers: peerFactory{peer: peer}})
			var gotErr error
			events := 0
			for event, eventErr := range executor.Subscribe(t.Context(), call, protocol.SubscribeToTaskRequest{ID: "public-task"}) {
				if event != nil {
					events++
				}
				if eventErr != nil {
					gotErr = eventErr
				}
			}
			if events != 1 {
				t.Fatalf("events = %d, want 1", events)
			}
			assertSanitized(t, gotErr, tc.wantErr)
		})
	}
}

func TestSendPushConfigError(t *testing.T) {
	pushConfig := &protocol.SendMessageConfig{
		PushConfig: &protocol.PushConfig{URL: "https://callback.example/push"},
	}

	for _, tc := range []struct {
		name      string
		streaming bool
		params    protocol.SendMessageRequest
		wantErr   error
	}{
		{
			name:      "unary send with PushConfig returns ErrPushNotificationNotSupported",
			streaming: false,
			params: protocol.SendMessageRequest{
				Message: fixtureMessage().Message,
				Config:  pushConfig,
			},
			wantErr: agents.ErrPushNotificationNotSupported,
		},
		{
			name:      "streaming send with PushConfig returns ErrPushNotificationNotSupported",
			streaming: true,
			params: protocol.SendMessageRequest{
				Message: fixtureMessage().Message,
				Config:  pushConfig,
			},
			wantErr: agents.ErrPushNotificationNotSupported,
		},
		{
			name:      "malformed send with PushConfig still returns ErrInvalidParameters",
			streaming: false,
			params: protocol.SendMessageRequest{
				Config: pushConfig,
			},
			wantErr: agents.ErrInvalidParameters,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := taskFixture{
				dispatch: newDispatch(),
				intents:  make(chan tasks.SendIntent, 4),
				states:   make(chan tasks.State, 4),
			}
			sends := make(chan protocol.SendMessageRequest, 4)
			executor := agents.New(agents.Options{
				Tasks: store,
				Peers: peerFactory{peer: peerFixture{sends: sends}},
			})
			var err error
			if tc.streaming {
				for _, eventErr := range executor.SendStream(t.Context(), fixtureCall(), tc.params) {
					err = eventErr
					break
				}
			} else {
				_, err = executor.Send(t.Context(), fixtureCall(), tc.params)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if len(store.intents) != 0 || len(sends) != 0 {
				t.Fatalf("rejected send should not prepare or dispatch: intents=%d sends=%d", len(store.intents), len(sends))
			}
		})
	}
}
