package surface

const MaxBodyBytes int64 = 1 << 30

func ValidBodyLimit(value *int64) bool { return value == nil || *value > 0 && *value <= MaxBodyBytes }

func LowerBodyLimit(installation int64, route *int64) int64 {
	if route != nil && *route > 0 {
		return min(installation, *route)
	}
	return installation
}
