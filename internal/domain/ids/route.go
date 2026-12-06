package ids

import "regexp"

var (
	routeSlug  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
	selectorID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

func ValidRouteSlug(value string) bool {
	return routeSlug.MatchString(value)
}

func ValidSelectorID(value string) bool {
	return selectorID.MatchString(value)
}
