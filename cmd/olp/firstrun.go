package main

import (
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const databasePasswordFile = "postgres_password"

type generatedFile struct {
	name     string
	contents string
	mode     fs.FileMode
}

func initSecrets(args []string, out io.Writer) error {
	f := flag.NewFlagSet("init-secrets", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("dir", "", "directory for OLP secret files")
	databaseDir := f.String("database-dir", "", "directory for the PostgreSQL password file, mounted only by PostgreSQL")
	const usage = "usage: olp init-secrets --dir DIR [--database-dir DIR]"
	if err := f.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := fmt.Fprintln(out, usage)
		return err
	} else if err != nil || f.NArg() != 0 || *dir == "" {
		return errors.New(usage)
	}
	masterKey, err := randomBase64()
	if err != nil {
		return err
	}
	hmacKey, err := randomBase64()
	if err != nil {
		return err
	}
	bootstrapToken, err := randomHex()
	if err != nil {
		return err
	}

	proxyToken, err := randomHex()
	if err != nil {
		return err
	}
	files := []generatedFile{
		{"olp_plugin_proxy_token", proxyToken, 0600},
		{"olp_master_key", fmt.Sprintf(`{"active_version":1,"keys":[{"version":1,"key":%q}]}`, masterKey), 0400},
		{"olp_auth_hmac_key", hmacKey, 0400},
		{"olp_bootstrap_token", bootstrapToken, 0400},
	}
	if *databaseDir != "" {
		password, err := initDatabasePassword(*databaseDir, out)
		if err != nil {
			return err
		}
		files = append(files, generatedFile{databasePasswordFile, password, 0400}, generatedFile{"pgpass", "*:*:*:*:" + pgpassEscape(password), 0400})
	}
	for _, file := range files {
		if err := writeMissing(*dir, file, out); err != nil {
			return err
		}
	}
	return syncSecretDirectory(*dir)
}

func initDatabasePassword(dir string, out io.Writer) (string, error) {
	value, err := randomHex()
	if err != nil {
		return "", err
	}
	if err := writeMissing(dir, generatedFile{databasePasswordFile, value, 0444}, out); err != nil {
		return "", err
	}
	if err := syncSecretDirectory(dir); err != nil {
		return "", err
	}
	password, err := secrets.ReadRawFile(filepath.Join(dir, databasePasswordFile))
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(password), "\n"), nil
}

func (c SecretsConfig) bootstrapToken() (string, bool) {
	if c.BootstrapTokenFile != "" {
		return secrets.ReadBootstrapToken(c.BootstrapTokenFile)
	}
	token := strings.TrimSpace(c.BootstrapToken)
	if len(token) < 32 || len(token) > 256 {
		return "", false
	}
	return token, true
}

func setupToken(getenv func(string) string, out io.Writer) error {
	token, ok := (SecretsConfig{BootstrapToken: getenv("OLP_BOOTSTRAP_TOKEN"), BootstrapTokenFile: getenv("OLP_BOOTSTRAP_TOKEN_FILE")}).bootstrapToken()
	if !ok {
		return errors.New("no bootstrap token is configured: set OLP_BOOTSTRAP_TOKEN or OLP_BOOTSTRAP_TOKEN_FILE to supply a 32-256 byte token")
	}
	origin := strings.TrimSuffix(cmp.Or(getenv("OLP_PUBLIC_ORIGIN"), "http://127.0.0.1:8080"), "/")
	_, err := fmt.Fprintf(out, "Open %s/setup and paste this one-time setup token:\n%s\n", origin, token)
	return err
}

func writeMissing(dir string, file generatedFile, out io.Writer) error {
	target := filepath.Join(dir, file.name)
	if err := checkExistingSecret(target); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+file.name+"-")
	if err != nil {
		return fmt.Errorf("cannot create %s: %w", target, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, writeErr := tmp.WriteString(file.contents + "\n")
	if err := errors.Join(writeErr, tmp.Chmod(file.mode), tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("cannot write %s: %w", target, err)
	}
	if err := os.Link(tmp.Name(), target); errors.Is(err, fs.ErrExist) {
		return checkExistingSecret(target)
	} else if err != nil {
		return fmt.Errorf("cannot create %s: %w", target, err)
	}
	_, err = fmt.Fprintf(out, "created %s\n", target)
	return err
}

func checkExistingSecret(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("cannot inspect %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot keep %s: expected a regular file", path)
	}
	return nil
}

func syncSecretDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot open secret directory: %w", err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("cannot sync secret directory: %w", err)
	}
	return nil
}

func randomBytes() ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, errors.New("cannot generate random secret material")
	}
	return b, nil
}

func randomHex() (string, error) {
	b, err := randomBytes()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomBase64() (string, error) {
	b, err := randomBytes()
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func pgpassEscape(value string) string {
	return strings.NewReplacer(`\`, `\\`, ":", `\:`).Replace(value)
}
