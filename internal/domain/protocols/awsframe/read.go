package awsframe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// ReadEvent checks the advertised length before the maintained AWS decoder
// allocates headers or payload, and lets that decoder verify both CRCs.
func ReadEvent(r io.Reader, limit int) (eventstream.Message, error) {
	msg, _, err := ReadEventWith(eventstream.NewDecoder(), r, limit)
	return msg, err
}

// ReadEventWith reads and validates one framed AWS event using decoder,
// returning both the decoded message and the original raw frame bytes.
func ReadEventWith(decoder *eventstream.Decoder, r io.Reader, limit int) (eventstream.Message, []byte, error) {
	if decoder == nil {
		decoder = eventstream.NewDecoder()
	}
	var prelude [12]byte
	if _, e := io.ReadFull(r, prelude[:]); e != nil {
		return eventstream.Message{}, nil, e
	}
	size := binary.BigEndian.Uint32(prelude[:4])
	if limit <= 0 || uint64(size) > uint64(limit) {
		return eventstream.Message{}, nil, wire.ErrEventTooLarge
	}
	if size < 16 {
		return eventstream.Message{}, nil, &wire.ProtocolError{Detail: "invalid AWS event length"}
	}
	headerBytes := binary.BigEndian.Uint32(prelude[4:8])
	if headerBytes > size-16 {
		return eventstream.Message{}, nil, &wire.ProtocolError{Detail: "invalid AWS header length"}
	}
	frame := make([]byte, int(size))
	copy(frame, prelude[:])
	if _, err := io.ReadFull(r, frame[12:]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return eventstream.Message{}, nil, err
	}
	if err := ValidateHeaders(frame[12 : 12+headerBytes]); err != nil {
		return eventstream.Message{}, nil, err
	}
	msg, err := decoder.Decode(bytes.NewReader(frame), nil)
	return msg, frame, err
}
