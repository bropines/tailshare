package main

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A received URL can only be opened after a local action. Never forward a
// file path, OS command, control character or raw quote to a URI handler.
func linkScheme(value string) string {
	if len(value) > 16<<10 || !utf8.ValidString(value) || strings.ContainsAny(value, "\\\"<>") || strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return ""
	}
	for _, escaped := range []string{"%0a", "%0d", "%00"} {
		if strings.Contains(strings.ToLower(value), escaped) {
			return ""
		}
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ""
	}
	switch u.Scheme {
	case "http", "https", "tg", "discord", "spotify", "steam", "zoommtg":
		return u.Scheme
	}
	return ""
}
