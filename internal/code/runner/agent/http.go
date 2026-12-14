package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
	"github.com/tyk-swe/olp/internal/code/wire"
)

func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		reject(w, http.StatusMethodNotAllowed)
		return
	}
	if !a.enter(r.Context()) {
		reject(w, http.StatusServiceUnavailable)
		return
	}
	defer a.leave()
	if r.URL.Path == "/fetch" {
		a.fetch(w, r)
		return
	}
	out, err := a.control(r)
	if errors.Is(err, errInvalid) {
		reject(w, http.StatusBadRequest)
		return
	}
	if err != nil {
		reject(w, http.StatusBadGateway)
		return
	}
	data, err := json.Marshal(out)
	if err != nil || len(data) > protocol.MaxResponse {
		reject(w, http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func reject(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":"runner request failed"}`)
}

func decode[T any](r *http.Request, limit int64) (T, bool) {
	var in T
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
	decoder.DisallowUnknownFields()
	ok := decoder.Decode(&in) == nil && errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF)
	return in, ok
}

func (a *Agent) control(r *http.Request) (protocol.Snapshot, error) {
	switch r.URL.Path {
	case "/initialize":
		if in, ok := decode[protocol.Initialize](r, protocol.MaxResponse); ok {
			return a.initialize(r.Context(), in)
		}
	case "/command":
		if in, ok := decode[protocol.Command](r, protocol.MaxState); ok {
			return a.command(r.Context(), in, false)
		}
	case "/snapshot":
		if n, err := io.CopyN(io.Discard, r.Body, 1); n == 0 && errors.Is(err, io.EOF) {
			return a.snapshot(protocol.Result{})
		}
	}
	return protocol.Snapshot{}, errInvalid
}

func (a *Agent) fetch(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[protocol.Inference](r, 2*wire.MaxBody)
	if !ok || a.rpc == nil || !a.current.SignedIn || in.Identity == "" || in.Identity != a.identity {
		reject(w, http.StatusBadRequest)
		return
	}
	for _, m := range a.current.Models {
		if m.ID != in.Model || m.Protocol != in.Protocol {
			continue
		}
		res, err := provider.Fetch(r.Context(), a.rpc, a.current, m, in.Session, r.Header, in.Body)
		if errors.Is(err, provider.ErrExpired) {
			a.expire()
			reject(w, http.StatusUnauthorized)
			return
		}
		if err != nil {
			reject(w, http.StatusBadGateway)
			return
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode >= 400 {
			reject(w, res.StatusCode)
			return
		}
		w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
		w.WriteHeader(res.StatusCode)
		controller := http.NewResponseController(w)
		if controller.Flush() != nil {
			panic(http.ErrAbortHandler)
		}
		if _, err := io.Copy(flushingWriter{w, controller}, res.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}
	reject(w, http.StatusBadRequest)
}

type flushingWriter struct {
	writer     io.Writer
	controller *http.ResponseController
}

func (f flushingWriter) Write(data []byte) (int, error) {
	n, err := f.writer.Write(data)
	if err != nil {
		return n, err
	}
	return n, f.controller.Flush()
}
