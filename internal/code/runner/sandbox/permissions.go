package sandbox

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

type Permissions struct {
	Origins     []string `json:"origins"`
	Files       []string `json:"files"`
	Executables []string `json:"executables"`
}

func (p Permissions) Validate() error {
	for _, raw := range p.Origins {
		if _, err := parseOrigin(raw); err != nil {
			return err
		}
	}
	for _, file := range p.Files {
		if !safeGrant(file, true) || strings.HasPrefix(file, "/usr/") || strings.HasPrefix(file, "/bin/") {
			return fmt.Errorf("invalid file grant %q", file)
		}
	}
	names := make(map[string]bool)
	for _, exe := range p.Executables {
		name := path.Base(exe)
		if names[name] || !safeGrant(exe, false) || shell(name) || name == "bun" || name == "olp-runner" {
			return fmt.Errorf("invalid executable grant %q", exe)
		}
		names[name] = true
	}
	return nil
}

func shell(name string) bool {
	switch name {
	case "sh", "bash", "dash", "zsh", "fish", "ksh", "ash", "csh", "tcsh", "busybox", "toybox":
		return true
	}
	return false
}

func safeGrant(file string, data bool) bool {
	if !safePath(file) || strings.HasSuffix(file, ".sock") || strings.HasPrefix(file, "/var/") {
		return false
	}
	parent, app, config := strings.Cut(file, "/.config/")
	if data && config && parent != "" && !strings.HasPrefix(app, ".") {
		return !sensitivePath(parent) && !sensitivePath(app)
	}
	return !sensitivePath(file)
}

func sensitivePath(file string) bool {
	for part := range strings.SplitSeq(file, "/") {
		if sensitive(part) {
			return true
		}
	}
	return false
}

func sensitive(part string) bool {
	switch strings.ToLower(part) {
	case ".azure", ".pki", ".password-store", ".git-credentials", ".kubeconfig", ".xauthority", ".iceauthority",
		".codex", ".claude", ".gemini", ".pi", ".olp", "gcloud", "gh", "glab", "keyrings",
		"credentials", "credentials.json", "auth.json", "account.json", "token", "tokens.json",
		"secrets", "secrets.json", "id_rsa", "id_ed25519":
		return true
	case ".ssh", ".aws", ".gnupg", ".config", ".docker", ".kube", ".netrc", ".git", ".npmrc", ".env":
		return true
	}
	return strings.HasPrefix(part, ".env.")
}

func safePath(file string) bool {
	if !path.IsAbs(file) || path.Clean(file) != file || strings.Contains(file, ":") || strings.IndexFunc(file, unicode.IsControl) >= 0 {
		return false
	}
	parts := strings.Split(file[1:], "/")
	if len(parts) < 2 {
		return false
	}
	switch parts[0] {
	case "home", "Users", "opt", "mnt", "media", "srv":
		if len(parts) < 3 {
			return false
		}
	case "usr":
		if (parts[1] != "bin" || len(parts) != 3) && (len(parts) != 4 || parts[1] != "local" || parts[2] != "bin") {
			return false
		}
	case "bin":
		if len(parts) != 2 {
			return false
		}
	case "var":
		return len(parts) >= 4 && parts[1] == "lib"
	case "sandbox-home", "root", "etc", "dev", "sys", "proc", "run", "boot", "lib", "lib32", "lib64", "sbin", "state", "plugin", "runtime", "proxy":
		return false
	}
	return true
}

type origin struct {
	scheme, address string
	policy          egress.Policy
}

func parseOrigin(raw string) (origin, error) {
	invalid := errors.New("expected an exact HTTPS origin or loopback HTTP origin with an explicit port")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || raw != u.Scheme+"://"+u.Host || strings.ContainsAny(raw, "%?#") || strings.HasSuffix(raw, ":") {
		return origin{}, invalid
	}
	host := strings.ToLower(u.Hostname())
	ip, _ := netip.ParseAddr(host)
	loop := ip.IsLoopback() || host == "localhost"
	if u.Scheme != "https" && !(u.Scheme == "http" && loop && u.Port() != "") {
		return origin{}, invalid
	}
	if strings.HasPrefix(u.Host, "[") != ip.Is6() || strings.HasSuffix(host, ".") {
		return origin{}, invalid
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
		return origin{}, invalid
	}
	policy := egress.Policy{}
	if loop {
		policy = egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	}
	if err := policy.ValidateHost(u.Host); err != nil {
		return origin{}, invalid
	}
	return origin{u.Scheme, net.JoinHostPort(host, port), policy}, nil
}
