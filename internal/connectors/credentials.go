package connectors

import "errors"

var ErrAuthentication = errors.New("provider authentication failed")

var ErrCredentialRejected error = rejected{}

type rejected struct{}

func (rejected) Error() string        { return ErrAuthentication.Error() }
func (rejected) Is(target error) bool { return target == ErrAuthentication }

type AuthMode string

const (
	AuthNone              AuthMode = "none"
	AuthAPIKey            AuthMode = "api_key"
	AuthHeaders           AuthMode = "headers"
	AuthADC               AuthMode = "adc"
	AuthServiceAccount    AuthMode = "service_account"
	AuthAzureDefault      AuthMode = "azure_default"
	AuthAzureClientSecret AuthMode = "azure_client_secret"
	AuthDefaultChain      AuthMode = "default_chain"
	AuthStatic            AuthMode = "static"
	AuthIBMIAM            AuthMode = "ibm_iam"
	AuthStaticCredential  AuthMode = "static_credential"
	AuthGrant             AuthMode = "grant"
)

func SecretRequired(mode AuthMode) bool {
	switch mode {
	case AuthNone, AuthADC, AuthAzureDefault, AuthDefaultChain:
		return false
	default:
		return true
	}
}

func ValidateCredentialSource(source string, kind Kind, mode AuthMode) error {
	switch source {
	case "", "operator":
		return nil
	case "caller":
		if kind != KindPlugin && (mode == AuthAPIKey || mode == AuthHeaders || mode == AuthStatic) {
			return nil
		}
		return errors.New("Caller credentials require API-key, declared-header, or static AWS authentication on a built-in connector.")
	default:
		return errors.New("Choose operator or caller credentials.")
	}
}
