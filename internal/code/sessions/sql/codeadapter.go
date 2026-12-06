package sql

import (
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/connectors"
	"strings"
)

func Adapter(config string) string {
	var b strings.Builder
	b.WriteString("CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id'")
	for _, mapping := range codeadapter.ProfileAdapters() {
		b.WriteString(" WHEN '" + mapping.ProfileID + "' THEN '" + string(mapping.Adapter) + "'")
	}
	b.WriteString(" END END")
	return b.String()
}

func Adapters(connections string) string {
	order := make([]string, 0, len(codeadapter.ProfileAdapters()))
	seen := map[string]bool{}
	for _, mapping := range codeadapter.ProfileAdapters() {
		adapter := string(mapping.Adapter)
		if !seen[adapter] {
			seen[adapter] = true
			order = append(order, "'"+adapter+"'")
		}
	}
	return "(SELECT coalesce(jsonb_agg(adapter ORDER BY array_position(ARRAY[" + strings.Join(order, ",") + "],adapter)),'[]'::jsonb) FROM (SELECT DISTINCT " + Adapter("c.value") +
		" adapter FROM jsonb_each(" + connections + ") c) adapters WHERE adapter IS NOT NULL)"
}

func AllowanceSignal(config string) string {
	var b strings.Builder
	b.WriteString("CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id'")
	for _, mapping := range codeadapter.ProfileAllowanceSignals() {
		b.WriteString(" WHEN '" + mapping.ProfileID + "' THEN '" + string(mapping.Info.Signal) + "'")
	}
	b.WriteString(" ELSE '" + string(codeadapter.AllowanceSignalNone) + "' END ELSE '" + string(codeadapter.AllowanceSignalNone) + "' END")
	return b.String()
}

func AllowanceSignalReason(config string) string {
	clauses := []string{}
	for _, mapping := range codeadapter.ProfileAllowanceSignals() {
		if mapping.Info.Reason != "" {
			clauses = append(clauses, "WHEN '"+mapping.ProfileID+"' THEN '"+mapping.Info.Reason+"'")
		}
	}
	if len(clauses) == 0 {
		return "NULL::text"
	}
	return "CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id' " + strings.Join(clauses, " ") + " END END"
}

func PublishedCredentialMatch(connection string) string {
	return "c.plugin_digest=" + connection + "->>'profile_revision' AND c.profile_id=" + connection + "->>'profile_id'"
}
