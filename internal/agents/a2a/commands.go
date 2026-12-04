package a2a

import (
	"encoding/json"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/tyk-swe/olp/internal/agents"
)

type command interface{ command() }
type sendCommand struct {
	params    protocol.SendMessageRequest
	streaming bool
}
type getCommand struct{ params protocol.GetTaskRequest }
type cancelCommand struct{ params protocol.CancelTaskRequest }
type subscribeCommand struct {
	params protocol.SubscribeToTaskRequest
}

func (sendCommand) command()      {}
func (getCommand) command()       {}
func (cancelCommand) command()    {}
func (subscribeCommand) command() {}

func decodeRequest(request rpcRequest) (command, error) {
	switch request.Method {
	case "SendMessage", "SendStreamingMessage":
		var value protocol.SendMessageRequest
		if json.Unmarshal(request.Params, &value) != nil {
			return nil, agents.ErrInvalidParameters
		}
		return sendCommand{params: value, streaming: request.Method == "SendStreamingMessage"}, nil
	case "GetTask":
		var value protocol.GetTaskRequest
		if json.Unmarshal(request.Params, &value) != nil {
			return nil, agents.ErrInvalidParameters
		}
		return getCommand{params: value}, nil
	case "CancelTask":
		var value protocol.CancelTaskRequest
		if json.Unmarshal(request.Params, &value) != nil {
			return nil, agents.ErrInvalidParameters
		}
		return cancelCommand{params: value}, nil
	case "SubscribeToTask":
		var value protocol.SubscribeToTaskRequest
		if json.Unmarshal(request.Params, &value) != nil {
			return nil, agents.ErrInvalidParameters
		}
		return subscribeCommand{params: value}, nil
	default:
		return nil, errMethodNotDeclared
	}
}
