package awsframe

import (
	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// Header returns the string value of the named EventStream header, or "" when absent.
func Header(message eventstream.Message, name string) string {
	if v := message.Headers.Get(name); v != nil {
		return v.String()
	}
	return ""
}

// StreamError parses a Bedrock EventStream exception or error frame into a typed UpstreamError.
func StreamError(message eventstream.Message, limit int) *wire.UpstreamError {
	var code string
	switch Header(message, ":message-type") {
	case "error":
		code = Header(message, ":error-code")
	case "exception":
		code = Header(message, ":exception-type")
	default:
		code = Header(message, ":exception-type")
		if code == "" {
			code = Header(message, ":error-code")
		}
	}
	msg := Header(message, ":error-message")
	if msg == "" && len(message.Payload) > 0 {
		if doc, err := oif.ParseJSON(message.Payload, oif.Limits{MaxBytes: limit, AllowDuplicateKeys: true}); err == nil && doc.Root().Kind() == oif.Object {
			msg = wire.StringValue(wire.Field(doc.Root(), "message"))
			if msg == "" {
				msg = wire.StringValue(wire.Field(doc.Root(), "Message"))
			}
		}
	}
	if msg == "" {
		msg = "Bedrock stream failed"
	}
	return &wire.UpstreamError{Code: code, Message: msg}
}
