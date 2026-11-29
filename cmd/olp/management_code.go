package main

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/codemode/codeadmin"
	codesessionsmanage "github.com/tyk-swe/olp/internal/codesessions/manage"
)

func (m Management) registerCode(mux *http.ServeMux) {
	codesessionsmanage.New(m.Access).Register(mux)
	codeadmin.NewAPI(m.Access).Register(mux)
}
