package adapter

import (
	"slices"
	"strings"

	codemode "github.com/tyk-swe/olp/internal/code"
)

var permanentDeactivationCodes = []string{
	"account_deactivated",
	"account_suspended",
	"account_banned",
	"account_disabled",
	"account_terminated",
	"account_closed",
	"account_revoked",
	"account_not_found",
	"user_deactivated",
	"user_suspended",
	"user_banned",
	"user_disabled",
	"deactivated_workspace",
	"workspace_deactivated",
	"org_deactivated",
	"organization_disabled",
	"organization_suspended",
	"tos_violation",
	"terms_of_service_violation",
	"policy_violation",
	"abuse_detected",
}

var permanentDeactivationPhrases = []string{
	"account has been deactivated",
	"account is deactivated",
	"account deactivated",
	"account suspended",
	"account has been suspended",
	"account is suspended",
	"account banned",
	"account has been banned",
	"account is banned",
	"account has been disabled",
	"account is disabled",
	"account has been terminated",
	"account is terminated",
	"organization has been disabled",
	"organization has been suspended",
	"organization is disabled",
	"terms of service",
	"tos_violation",
}

// isAccountDeactivated matches confirmed permanent account suspension, ban,
// revocation, or terms-of-service violation error codes and messages.
// Transient authentication errors (e.g. token_expired, invalid_api_key,
// generic authentication_error) return false so they remain eligible for
// normal token refresh.
func isAccountDeactivated(errType, errCode, message string) bool {
	normType := strings.ToLower(strings.TrimSpace(errType))
	normCode := strings.ToLower(strings.TrimSpace(errCode))
	if normType != "" && slices.Contains(permanentDeactivationCodes, normType) {
		return true
	}
	if normCode != "" && slices.Contains(permanentDeactivationCodes, normCode) {
		return true
	}
	lower := strings.ToLower(message)
	for _, phrase := range permanentDeactivationPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func deactivatedClassification(envelope string) Classification {
	return Classification{
		Class:                codemode.CooldownEntitlement,
		Scope:                ScopeCredential,
		Envelope:             envelope,
		DeactivateCredential: true,
		SuppressFallback:     true,
	}
}

func classifyStandardRevocation(body []byte, envelope string) (Classification, bool) {
	document, typeName, code, _, ok := rejectionDocument(body)
	if !ok {
		return Classification{}, false
	}
	if typeName == "" {
		typeName, _ = lookupText(document, "/type")
	}
	message, _ := lookupText(document, "/error/message")
	if message == "" {
		message, _ = lookupText(document, "/message")
	}
	if isAccountDeactivated(typeName, code, message) {
		return deactivatedClassification(envelope), true
	}
	return Classification{}, false
}
