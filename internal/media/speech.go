package media

import (
	"encoding/binary"
	"net/http"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

type Speech struct {
	Input        string   `json:"input"`
	Voice        string   `json:"voice"`
	Format       *string  `json:"response_format"`
	Instructions *string  `json:"instructions"`
	Speed        *float64 `json:"speed"`
	StreamFormat *string  `json:"stream_format"`
}

var speechFields = []string{"input", "voice", "response_format", "instructions", "speed", "stream_format"}

type speechRequestWire struct {
	Model        string   `json:"model"`
	Input        string   `json:"input"`
	Voice        string   `json:"voice"`
	Format       *string  `json:"response_format,omitempty"`
	Instructions *string  `json:"instructions,omitempty"`
	Speed        *float64 `json:"speed,omitempty"`
	StreamFormat *string  `json:"stream_format,omitempty"`
}

func (Speech) Operation() Operation    { return OpSpeech }
func (Speech) uploads() []staging.Part { return nil }
func (p Speech) streaming() bool       { return ptr.Value(p.StreamFormat) == "sse" }

func DecodeSpeech(body []byte) (*Request, *Error) {
	route, p, source, extra, failure := decodeJSON[Speech](body, speechFields...)
	switch {
	case failure != nil:
		return nil, failure
	case p.Input == "":
		return nil, invalidMedia("The speech input is required.")
	case p.Voice == "":
		return nil, invalidMedia("The speech voice is required.")
	case p.Speed != nil && (*p.Speed < 0.25 || *p.Speed > 4.0):
		return nil, invalidMedia("The speech speed must be between 0.25 and 4.0.")
	}
	return newJSONRequest(route, p, extra, source)
}

func encodeSpeech(r *Request, p Speech, _ connectors.Config, model string) (*UpstreamCall, *Error) {
	payload := speechRequestWire{
		Model:        model,
		Input:        p.Input,
		Voice:        p.Voice,
		Format:       p.Format,
		Instructions: p.Instructions,
		Speed:        p.Speed,
		StreamFormat: p.StreamFormat,
	}
	body, failure := encodeRequestJSON(payload, r.jsonExtra)
	if failure != nil {
		return nil, failure
	}
	return &UpstreamCall{Method: http.MethodPost, Endpoint: Path{Path: "audio/speech"}, Accept: "application/json",
		Body: JSONBody(body), Response: audioReply(p.streaming()), Ambiguous: true}, nil
}

func audioReply(stream bool) Response {
	if stream {
		return EventReply{}
	}
	return AudioReply{}
}

func SilentWAV(milliseconds int) []byte {
	return wavFromPCM(make([]byte, 16000*max(milliseconds, 0)/1000*2), 16000)
}

func wavFromPCM(pcm []byte, rate uint32) []byte {
	const bytesPerSample = 2
	data := len(pcm)
	wav := make([]byte, 44, 44+data)
	copy(wav[0:], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], uint32(36+data))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], rate)
	binary.LittleEndian.PutUint32(wav[28:], rate*bytesPerSample)
	binary.LittleEndian.PutUint16(wav[32:], bytesPerSample)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], uint32(data))
	return append(wav, pcm...)
}
