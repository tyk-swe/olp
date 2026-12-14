package protocols

import (
	"mime"
	"strings"
)

func mediaSubtype(value string) string {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return ""
	}
	_, subtype, _ := strings.Cut(mediaType, "/")
	return subtype
}
