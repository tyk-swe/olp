package cache

import (
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
)

func Encode(doc oif.Document) []byte { return canonical.Encode(doc.Root()) }
