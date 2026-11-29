package codeadapter

import (
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
)

type AllowanceSignal string

const (
	AllowanceSignalProven             AllowanceSignal = "proven"
	AllowanceSignalNone               AllowanceSignal = "none"
	AllowanceSignalRemainsUnqualified AllowanceSignal = "remains-unqualified"
)

type AllowanceSignalInfo struct {
	Signal          AllowanceSignal
	Reason          string
	ActiveQualified bool
}

func (v Vendor) AllowanceSignal(profileID string) AllowanceSignalInfo {
	if !slices.Contains(v.profiles, profileID) {
		return AllowanceSignalInfo{Signal: AllowanceSignalNone}
	}
	if info, ok := v.allowanceSignals[profileID]; ok {
		return info
	}
	return AllowanceSignalInfo{Signal: AllowanceSignalNone}
}

func QualifiedProfileIDs() []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, vendor := range vendors {
			for _, profile := range vendor.profiles {
				if vendor.AllowanceSignal(profile).ActiveQualified && !yield(profile) {
					return
				}
			}
		}
	})
}

func SQLAllowanceSignal(config string) string {
	var b strings.Builder
	b.WriteString("CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id'")
	for _, vendor := range vendors {
		for _, profile := range vendor.profiles {
			if info, ok := vendor.allowanceSignals[profile]; ok {
				b.WriteString(" WHEN '" + profile + "' THEN '" + string(info.Signal) + "'")
			}
		}
	}
	b.WriteString(" ELSE '" + string(AllowanceSignalNone) + "' END ELSE '" + string(AllowanceSignalNone) + "' END")
	return b.String()
}

func SQLAllowanceSignalReason(config string) string {
	clauses := []string{}
	for _, vendor := range vendors {
		for _, profile := range vendor.profiles {
			if info, ok := vendor.allowanceSignals[profile]; ok && info.Reason != "" {
				clauses = append(clauses, "WHEN '"+profile+"' THEN '"+info.Reason+"'")
			}
		}
	}
	if len(clauses) == 0 {
		return "NULL::text"
	}
	return "CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id' " + strings.Join(clauses, " ") + " END END"
}

func AllowanceSignalForProfile(kind connectors.Kind, authMode connectors.AuthMode, profileID string) (AllowanceSignalInfo, bool) {
	vendor, ok := ForConnection(kind, authMode, profileID)
	if !ok {
		return AllowanceSignalInfo{}, false
	}
	return vendor.AllowanceSignal(profileID), true
}
