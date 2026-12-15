package dockerproxy

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	EngineURL      string
	Token          string
	InstallationID string
	RunnerImage    string
	NetworkName    string
}

type Server struct {
	engine                       endpoint
	installation, image, network string
	auth                         [sha256.Size]byte
	routes                       *http.ServeMux
}

const component = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*`
const hostPart = `[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?`

var imageRef = regexp.MustCompile(`^(?:` + hostPart + `(?:\.` + hostPart + `)*(?::[0-9]+)?/)?` +
	component + `(?:/` + component + `)*(?::[\w][\w.-]{0,127}(?:@sha256:[a-f0-9]{64})?|@sha256:[a-f0-9]{64})$`)

func ValidImage(image string) bool {
	return imageRef.MatchString(image)
}

func NewServer(cfg Config) (*Server, error) {
	name := regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$")
	if strings.TrimSpace(cfg.Token) == "" || !name.MatchString(cfg.InstallationID) || !ValidImage(cfg.RunnerImage) || !name.MatchString(cfg.NetworkName) {
		return nil, errors.New("proxy requires token, installation ID, tagged or digest-pinned image and network")
	}
	switch cfg.NetworkName {
	case "host", "none", "bridge", "default":
		return nil, errors.New("expected dedicated internal network")
	}
	engine, err := newEndpoint(cmp.Or(cfg.EngineURL, "unix:///var/run/docker.sock"), "", 10*time.Second)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	s := &Server{
		engine: engine, installation: cfg.InstallationID,
		image: cfg.RunnerImage, network: cfg.NetworkName,
		auth: sha256.Sum256([]byte("Bearer " + cfg.Token)), routes: mux,
	}
	mux.HandleFunc("GET "+containers, s.list)
	mux.HandleFunc("POST "+containers+"/stage", s.create("container-stage"))
	mux.HandleFunc("POST "+containers+"/runner", s.create("container-serve"))
	mux.HandleFunc("GET "+containers+"/{id}", s.managed)
	mux.HandleFunc("DELETE "+containers+"/{id}", s.managed)
	mux.HandleFunc("GET "+containers+"/{id}/logs", s.managed)
	return s, nil
}

func (s *Server) Handler() http.Handler { return s }

func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{Addr: addr, Handler: s,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 65 * time.Second,
		IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == "GET" && r.URL.Path == "/healthz" {
		if s.engine.call(r.Context(), "GET", "/_ping", nil, nil) != nil {
			fail(w, 503)
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
		return
	}
	actual := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	if subtle.ConstantTimeCompare(actual[:], s.auth[:]) != 1 || len(r.Header.Values("Authorization")) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, 401)
		return
	}
	s.routes.ServeHTTP(w, r)
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int) {
	respond(w, status, map[string]string{"error": http.StatusText(status)})
}

type labels map[string]string

func (s *Server) owns(l labels) bool {
	return l["olp.managed"] == "true" && l["olp.installation"] == s.installation
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	filters, err := json.Marshal(map[string][]string{"label": {"olp.managed=true", "olp.installation=" + s.installation}})
	if err != nil {
		fail(w, 500)
		return
	}
	var rows []struct {
		ID, State string
		Labels    labels
	}
	if s.engine.call(r.Context(), "GET", "/containers/json?all=1&filters="+url.QueryEscape(string(filters)), nil, &rows) != nil {
		fail(w, 502)
		return
	}
	result := make([]Container, 0, len(rows))
	for _, row := range rows {
		if s.owns(row.Labels) && containerID.MatchString(row.ID) {
			result = append(result, Container{ID: row.ID, State: row.State})
		}
	}
	respond(w, 200, result)
}

func (s *Server) remove(ctx context.Context, id string) error {
	return s.engine.call(ctx, "DELETE", "/containers/"+id+"?force=true&v=true", nil, nil)
}

func (s *Server) inspect(ctx context.Context, id string) (Container, error) {
	var info struct {
		ID     string
		Config struct{ Labels labels }
		State  struct {
			Status   string
			ExitCode int
		}
	}
	err := s.engine.call(ctx, "GET", "/containers/"+id+"/json", nil, &info)
	if err != nil {
		return Container{}, err
	}
	if info.ID != id || !s.owns(info.Config.Labels) {
		return Container{}, HTTPError(404)
	}
	return Container{ID: id, State: info.State.Status, ExitCode: info.State.ExitCode}, nil
}

func (s *Server) managed(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !containerID.MatchString(id) {
		fail(w, 400)
		return
	}
	info, err := s.inspect(r.Context(), id)
	if errors.Is(err, HTTPError(404)) {
		fail(w, 404)
		return
	}
	if err != nil {
		fail(w, 502)
		return
	}
	if r.Method == "DELETE" {
		if s.remove(r.Context(), id) != nil {
			fail(w, 502)
			return
		}
		w.WriteHeader(204)
		return
	}
	if strings.HasSuffix(r.Pattern, "/logs") {
		tail, err := logTail(r.URL.RawQuery)
		if err != nil {
			fail(w, 400)
			return
		}
		logs, err := s.logs(r.Context(), id, tail)
		if err != nil {
			fail(w, 502)
			return
		}
		respond(w, 200, logs)
		return
	}
	respond(w, 200, info)
}

func logTail(raw string) (int, error) {
	if raw == "" {
		return 100, nil
	}
	q, err := url.ParseQuery(raw)
	n, parseErr := strconv.Atoi(q.Get("tail"))
	if err != nil || len(q) != 1 || len(q["tail"]) != 1 || parseErr != nil || n < 1 || n > 1000 {
		return 0, errors.New("invalid tail")
	}
	return n, nil
}
