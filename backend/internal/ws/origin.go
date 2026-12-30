package ws

import (
	"net/http"
	"strings"
)

// CheckOrigin enforces an exact match against allowed origins (with trailing slashes trimmed).
// Empty origins and wildcard entries are always rejected.
func CheckOrigin(r *http.Request, allowed []string) bool {
	origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
	if origin == "" {
		return false
	}
	for _, a := range allowed {
		candidate := strings.TrimRight(strings.TrimSpace(a), "/")
		if candidate != "" && candidate != "*" && origin == candidate {
			return true
		}
	}
	return false
}
