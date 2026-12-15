package dockerproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

type hostConfig struct {
	Privileged, ReadonlyRootfs, AutoRemove bool
	CapDrop, SecurityOpt, Binds            []string
	NetworkMode                            string
	Memory, NanoCpus, PidsLimit            int64
	Tmpfs                                  map[string]string
}

type createPayload struct {
	Image, User string
	Cmd, Env    []string
	Labels      labels
	HostConfig  hostConfig
}

var allowedKey = regexp.MustCompile("^(OLP_[A-Z0-9_]+|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$")

func readEnv(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	var in *CreateRequest
	if dec.Decode(&in) != nil || in == nil || dec.Decode(new(json.RawMessage)) != io.EOF || r.URL.RawQuery != "" {
		return nil, false
	}
	env := make([]string, 0, len(in.Env))
	for _, k := range slices.Sorted(maps.Keys(in.Env)) {
		if !allowedKey.MatchString(k) || strings.ContainsAny(in.Env[k], "\x00\r\n") {
			return nil, false
		}
		env = append(env, k+"="+in.Env[k])
	}
	return env, true
}

func tmpfs(mib int64) string {
	return fmt.Sprintf("rw,noexec,nosuid,nodev,size=%dm,uid=65532,gid=65532,mode=0700", mib)
}

func (s *Server) policy(stage bool) hostConfig {
	scale := int64(1)
	if stage {
		scale = 2
	}
	return hostConfig{
		ReadonlyRootfs: true, AutoRemove: false,
		CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"},
		NetworkMode: s.network,
		Memory:      scale * (512 << 20),
		NanoCpus:    scale * 1_000_000_000,
		PidsLimit:   scale * 128,
		Tmpfs:       map[string]string{"/work": tmpfs(scale * 256), "/state": tmpfs(scale * 64), "/tmp": tmpfs(scale * 64)},
	}
}

func (s *Server) create(command string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		env, ok := readEnv(w, r)
		if !ok {
			fail(w, 400)
			return
		}
		ctx := r.Context()
		var network struct {
			Name     string
			Internal bool
		}
		if s.engine.call(ctx, "GET", "/networks/"+s.network, nil, &network) != nil || network.Name != s.network || !network.Internal {
			fail(w, 502)
			return
		}
		body, err := json.Marshal(createPayload{
			Image: s.image, User: "65532:65532", Cmd: []string{command}, Env: env,
			Labels:     labels{"olp.managed": "true", "olp.installation": s.installation},
			HostConfig: s.policy(command == "container-stage"),
		})
		if err != nil {
			fail(w, 500)
			return
		}
		var created struct{ ID string }
		if s.engine.call(ctx, "POST", "/containers/create", body, &created) != nil || !containerID.MatchString(created.ID) {
			fail(w, 502)
			return
		}
		if s.engine.call(ctx, "POST", "/containers/"+created.ID+"/start", nil, nil) != nil {
			cleanup := context.WithoutCancel(ctx)
			if _, err := s.inspect(cleanup, created.ID); err == nil {
				_ = s.remove(cleanup, created.ID)
			}
			fail(w, 502)
			return
		}
		respond(w, 201, Container{ID: created.ID})
	}
}
