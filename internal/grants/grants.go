// Package grants shares token limits, device polling and refresh locking
// between personal and provider grants.
package grants

import (
	"fmt"
	"strings"
	"time"
)

const (
	maxToken        = 16 << 10
	maxExpiresIn    = 10 * 365 * 24 * 60 * 60
	MaxDeviceTTL    = 30 * time.Minute
	MaxPollInterval = 5 * time.Minute
	defaultInterval = 5 * time.Second
	slowDown        = 5 * time.Second
	PollLease       = time.Minute
)

func ValidateTokenMaterial(accessToken, refreshToken string, expiresIn int64) error {
	switch {
	case accessToken == "" || len(accessToken) > maxToken || strings.ContainsAny(accessToken, "\r\n\x00"):
		return fmt.Errorf("access token is empty, exceeds 16 KiB or cannot be sent in a header")
	case len(refreshToken) > maxToken:
		return fmt.Errorf("refresh token exceeds 16 KiB")
	case expiresIn < 0 || expiresIn > maxExpiresIn:
		return fmt.Errorf("expiry must be within ten years")
	}
	return nil
}

func DevicePollInterval(interval time.Duration, slowed bool) time.Duration {
	if interval <= 0 {
		return defaultInterval
	}
	if slowed {
		return min(interval+slowDown, MaxPollInterval)
	}
	return min(interval, MaxPollInterval)
}
