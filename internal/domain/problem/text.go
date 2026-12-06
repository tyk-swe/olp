package problem

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

func ValidateText(field, value string, limit int) error {
	if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > limit {
		return Invalid(field, "Use 1–"+strconv.Itoa(limit)+" characters.")
	}
	return nil
}
