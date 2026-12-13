package ids

import "regexp"

var (
	routeSlug  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)
	selectorID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

func ValidRouteSlug(value string) bool {
	return routeSlug.MatchString(value)
}

func ValidSelectorID(value string) bool {
	return selectorID.MatchString(value)
}
