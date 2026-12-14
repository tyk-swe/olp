package coordination

import (
	"context"

	"github.com/valkey-io/valkey-go"
)

func (c *Client) Subscribe(ctx context.Context, channel string, receive func(string)) (<-chan error, func(), error) {
	conn, release := c.raw.Dedicate()
	lost := conn.SetPubSubHooks(valkey.PubSubHooks{
		OnMessage: func(msg valkey.PubSubMessage) { receive(msg.Message) },
	})
	command, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := conn.Do(command, conn.B().Subscribe().Channel(channel).Build()).Error(); err != nil {
		release()
		return nil, nil, commandError(err)
	}
	return lost, release, nil
}
