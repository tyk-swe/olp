package connectors

import (
	"cmp"
	"net/url"
	"strings"
)

const (
	vertexAI   = "aiplatform"
	documentAI = "documentai"
)

func googleHost(service, region string) string {
	switch {
	case region == "global":
		return service + ".googleapis.com"
	case service == vertexAI && (region == "us" || region == "eu"):
		return service + "." + region + ".rep.googleapis.com"
	}
	return region + "-" + service + ".googleapis.com"
}

func vertexResource(project, region string) string {
	return "projects/" + project + "/locations/" + region
}

func googleLocation(service, region, project string) string {
	return "https://" + googleHost(service, region) + "/v1/" + vertexResource(project, region)
}

func (c Config) VertexDestination(u *url.URL) bool {
	if u == nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || (u.Scheme != "https" && u.Scheme != "wss") {
		return false
	}
	base := c.Endpoint
	if base == "" {
		base = (Endpoints{}).DefaultProfileEndpoint(KindVertexAI, c.ProfileID, c.CloudRegion, c.CloudProject)
	}
	expected, err := url.Parse(base)
	return err == nil && strings.EqualFold(u.Hostname(), expected.Hostname()) && cmp.Or(u.Port(), "443") == cmp.Or(expected.Port(), "443")
}
