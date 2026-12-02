package access

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/access/authz"
)

func decodeOrganizations(data []byte, p *authz.Principal) error {
	orgs := map[string]string{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &orgs); err != nil {
			return err
		}
	}
	p.Organizations = orgs
	return nil
}
