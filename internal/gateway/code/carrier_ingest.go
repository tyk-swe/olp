package code

import (
	"bytes"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func withoutCarrier(body []byte, family wire.Format) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte("olpr")) && !bytes.Contains(body, []byte(`\u`)) {
		return body, false, nil
	}
	doc, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return nil, false, err
	}
	stripped, changed, err := protocols.StripReplay(doc, family)
	return stripped.Bytes(), changed, err
}
