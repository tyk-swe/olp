package codeadapter

import (
	"slices"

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

type ProfileAllowanceSignal struct {
	ProfileID string
	Info      AllowanceSignalInfo
}

func ProfileAllowanceSignals() []ProfileAllowanceSignal {
	return slices.Collect(func(yield func(ProfileAllowanceSignal) bool) {
		for _, vendor := range vendors {
			for _, profile := range vendor.profiles {
				if info, ok := vendor.allowanceSignals[profile]; ok && !yield(ProfileAllowanceSignal{ProfileID: profile, Info: info}) {
					return
				}
			}
		}
	})
}

func AllowanceSignalForProfile(kind connectors.Kind, authMode connectors.AuthMode, profileID string) (AllowanceSignalInfo, bool) {
	vendor, ok := ForConnection(kind, authMode, profileID)
	if !ok {
		return AllowanceSignalInfo{}, false
	}
	return vendor.AllowanceSignal(profileID), true
}
