package main

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/tyk-swe/olp/plugin"
)

const (
	deviceProfile   = "reference-device-chat"
	deviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"
)

func deviceChat() plugin.Profile {
	return plugin.Profile{
		ID: deviceProfile, Label: "Reference Chat Completions with device sign-in", Dialect: "openai-chat",
		Grant: &plugin.GrantAuthentication{Facts: []string{"account", "api_base"}},
		Hosting: plugin.Hosting{
			Address: "{grant.api_base}",
			Headers: map[string]string{"Authorization": "Bearer {credential}", "X-Reference-Account": "{grant.account}", "X-Reference-Client": "olp"},
		},
	}
}

type deviceSession struct {
	DeviceCode string `json:"device_code"`
}

func startDeviceAuthorization(ctx context.Context) (plugin.GrantAuthorization, error) {
	var issued struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int64  `json:"expires_in"`
		Interval        int64  `json:"interval"`
	}
	if err := call(ctx, "POST", authority+"/device/code", url.Values{"client_id": {clientID}}, "", &issued); err != nil {
		return plugin.GrantAuthorization{}, err
	}
	data, err := json.Marshal(deviceSession{DeviceCode: issued.DeviceCode})
	return plugin.GrantAuthorization{
		Device: &plugin.DeviceAuthorization{
			VerificationURL: issued.VerificationURI, UserCode: issued.UserCode, ExpiresIn: issued.ExpiresIn, Interval: issued.Interval,
		},
		Session: string(data),
	}, err
}

func (reference) PollGrant(ctx context.Context, poll plugin.GrantPoll) (plugin.Grant, error) {
	var s deviceSession
	if err := json.Unmarshal([]byte(poll.Session), &s); err != nil {
		return plugin.Grant{}, err
	}
	return issue(ctx, url.Values{"grant_type": {deviceGrantType}, "device_code": {s.DeviceCode}, "client_id": {clientID}}, upstream)
}
