package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/http"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

func (r *Resolver) Resolve(ctx context.Context, reference Reference) ([]byte, error) {
	if err := reference.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var secret []byte
	switch reference.Store {
	case "aws":
		config, err := r.awsConfig(ctx, reference.Region)
		if err != nil {
			return nil, err
		}
		input := &secretsmanager.GetSecretValueInput{SecretId: &reference.SecretID}
		if !reference.current() {
			input.VersionId = &reference.Version
		}
		output, err := secretsmanager.NewFromConfig(config).GetSecretValue(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("%w: AWS GetSecretValue failed", ErrUnavailable)
		}
		if output.VersionId == nil || !reference.current() && *output.VersionId != reference.Version {
			return nil, fmt.Errorf("%w: unexpected AWS secret version", ErrUnavailable)
		}
		if output.SecretString != nil {
			secret = []byte(*output.SecretString)
		} else {
			secret = output.SecretBinary
		}
	case "gcp":
		token, err := r.googleToken(ctx)
		if err != nil {
			return nil, err
		}
		var output struct {
			Name    string `json:"name"`
			Payload struct {
				Data string `json:"data"`
				CRC  string `json:"dataCrc32c"`
			} `json:"payload"`
		}
		version := reference.Version
		if reference.current() {
			version = "latest"
		}
		name := reference.SecretID + "/versions/" + version
		if err := requestJSON(ctx, r.client, http.MethodGet, "https://secretmanager.googleapis.com/v1/"+name+":access", bearer(token), nil, &output); err != nil {
			return nil, err
		}
		if !reference.matchesVersion(output.Name, "/versions/", numericVersion.MatchString) {
			return nil, fmt.Errorf("%w: unexpected Google secret version", ErrUnavailable)
		}
		secret, err = base64.StdEncoding.Strict().DecodeString(output.Payload.Data)
		checksum, crcErr := strconv.ParseUint(output.Payload.CRC, 10, 32)
		if err != nil || crcErr != nil || uint32(checksum) != crc32.Checksum(secret, crc32.MakeTable(crc32.Castagnoli)) {
			clear(secret)
			return nil, fmt.Errorf("%w: invalid Google secret checksum", ErrUnavailable)
		}
	case "azure":
		u, err := azureResource(reference.SecretID, "secrets", false)
		if err != nil {
			return nil, ErrUnavailable
		}
		token, err := r.azureToken(ctx, u.Hostname())
		if err != nil {
			return nil, err
		}
		if !reference.current() {
			u.Path += "/" + reference.Version
		}
		u.RawQuery = "api-version=7.4"
		var output struct {
			Value string `json:"value"`
			ID    string `json:"id"`
		}
		if err := requestJSON(ctx, r.vaultClient, http.MethodGet, u.String(), bearer(token), nil, &output); err != nil {
			return nil, err
		}
		if !reference.matchesVersion(output.ID, "/", func(version string) bool { return len(version) == 32 && component.MatchString(version) }) {
			return nil, fmt.Errorf("%w: unexpected Azure secret version", ErrUnavailable)
		}
		secret = []byte(output.Value)
	case "vault":
		u, err := vaultResource(reference.SecretID)
		if err != nil {
			return nil, ErrUnavailable
		}
		token, err := r.vaultToken(ctx, u)
		if err != nil {
			return nil, err
		}
		if !reference.current() {
			u.RawQuery = "version=" + reference.Version
		}
		var output struct {
			Data struct {
				Data     map[string]json.RawMessage `json:"data"`
				Metadata struct {
					Version   int64  `json:"version"`
					Destroyed bool   `json:"destroyed"`
					Deleted   string `json:"deletion_time"`
				} `json:"metadata"`
			} `json:"data"`
		}
		if err := requestJSON(ctx, r.vaultClient, http.MethodGet, u.String(), vaultHeaders(token), nil, &output); err != nil {
			return nil, err
		}
		if output.Data.Metadata.Version < 1 || !reference.current() && strconv.FormatInt(output.Data.Metadata.Version, 10) != reference.Version || output.Data.Metadata.Destroyed || output.Data.Metadata.Deleted != "" {
			return nil, fmt.Errorf("%w: Vault version missing, deleted or mismatched", ErrUnavailable)
		}
		var value string
		if json.Unmarshal(output.Data.Data[reference.Field], &value) != nil {
			return nil, fmt.Errorf("%w: missing or invalid Vault string field", ErrUnavailable)
		}
		secret = []byte(value)
	}
	if reference.Field != "" && reference.Store != "vault" {
		defer clear(secret)
		var fields map[string]json.RawMessage
		var value string
		if json.Unmarshal(secret, &fields) != nil || json.Unmarshal(fields[reference.Field], &value) != nil {
			return nil, fmt.Errorf("%w: missing or invalid secret string field", ErrUnavailable)
		}
		secret = []byte(value)
	}
	if len(secret) == 0 || len(secret) > maxSecret {
		clear(secret)
		return nil, ErrUnavailable
	}
	return secret, nil
}

func (r Reference) matchesVersion(id, separator string, valid func(string) bool) bool {
	version, ok := strings.CutPrefix(id, r.SecretID+separator)
	return ok && valid(version) && (r.current() || version == r.Version)
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}
func vaultHeaders(token string) map[string]string { return map[string]string{"X-Vault-Token": token} }
