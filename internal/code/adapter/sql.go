package adapter

import (
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
)

func SQLAdapter(config string) string {
	var b strings.Builder
	b.WriteString("CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id'")
	for _, mapping := range ProfileAdapters() {
		b.WriteString(" WHEN '" + mapping.ProfileID + "' THEN '" + string(mapping.Adapter) + "'")
	}
	b.WriteString(" END WHEN " + config + "->>'kind'='" + string(RunnerKind) + "' AND " + config + "->>'auth_mode'='" + string(RunnerAuth) + "'")
	b.WriteString(" AND (" + config + "->>'profile_id') COLLATE \"C\" ~ '" + runnerPattern + "' THEN " + config + "->>'profile_id' END")
	return b.String()
}

func SQLAdapters(connections string) string {
	order := make([]string, 0, len(ProfileAdapters()))
	seen := map[string]bool{}
	for _, mapping := range ProfileAdapters() {
		adapter := string(mapping.Adapter)
		if !seen[adapter] {
			seen[adapter] = true
			order = append(order, "'"+adapter+"'")
		}
	}
	return "(SELECT coalesce(jsonb_agg(adapter ORDER BY array_position(ARRAY[" + strings.Join(order, ",") + "],adapter),adapter COLLATE \"C\"),'[]'::jsonb) FROM (SELECT DISTINCT " + SQLAdapter("c.value") +
		" adapter FROM jsonb_each(" + connections + ") c) adapters WHERE adapter IS NOT NULL)"
}

func SQLAllowanceSignal(config string) string {
	var b strings.Builder
	b.WriteString("CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id'")
	for _, mapping := range ProfileAllowanceSignals() {
		b.WriteString(" WHEN '" + mapping.ProfileID + "' THEN '" + string(mapping.Info.Signal) + "'")
	}
	b.WriteString(" ELSE '" + string(AllowanceSignalNone) + "' END ELSE '" + string(AllowanceSignalNone) + "' END")
	return b.String()
}

func SQLAllowanceSignalReason(config string) string {
	clauses := []string{}
	for _, mapping := range ProfileAllowanceSignals() {
		if mapping.Info.Reason != "" {
			clauses = append(clauses, "WHEN '"+mapping.ProfileID+"' THEN '"+mapping.Info.Reason+"'")
		}
	}
	if len(clauses) == 0 {
		return "NULL::text"
	}
	return "CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id' " + strings.Join(clauses, " ") + " END END"
}

func SQLRunnerNotGemini(col string) string {
	return col + " NOT LIKE 'magpie-gemini-%'"
}

func SQLRunnerProtocol(col string) string {
	return "split_part(" + col + ",'-',2)"
}
