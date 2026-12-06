package main

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/code/admin"
	sessionsadmin "github.com/tyk-swe/olp/internal/code/sessions/admin"
)

func (m Management) registerCode(mux *http.ServeMux) {
	sessionsadmin.New(m.Access).Register(mux)
	admin.NewAPI(m.Access).Register(mux)
}
