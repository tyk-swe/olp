package source

import "github.com/tyk-swe/olp/internal/domain/oif"

var errTrailingData = oif.ErrTrailingData

func decodeStrict(raw []byte, destination any) error {
	return oif.DecodeStrict(raw, destination)
}
