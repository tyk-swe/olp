package codewire

import (
	"bytes"
	"errors"
	"io"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

const MaxBody = 16 << 20

func Decode(raw []byte, encoding string, limit int64) ([]byte, error) {
	if int64(len(raw)) > limit {
		return nil, codemode.Refuse(413, "code_body_too_large")
	}
	decoded, err := httpwire.Decode(bytes.NewReader(raw), encoding, limit)
	if err != nil {
		return nil, decodeRefusal(err)
	}
	return decoded, nil
}

func OpenDecoder(reader io.Reader, encoding string, limit int64) (io.ReadCloser, error) {
	decoded, err := httpwire.OpenDecoder(reader, encoding, limit)
	if err != nil {
		return nil, decodeRefusal(err)
	}
	return decoded, nil
}

func decodeRefusal(err error) error {
	switch {
	case errors.Is(err, httpwire.ErrBodyTooLarge):
		return codemode.Refuse(413, "code_body_too_large")
	case errors.Is(err, httpwire.ErrEncodingUnsupported):
		return codemode.Refuse(415, "code_encoding_unsupported")
	default:
		return codemode.Refuse(400, "code_encoding_invalid")
	}
}

func field(value oif.Value, name string) oif.Value { child, _ := value.Lookup(name); return child }
