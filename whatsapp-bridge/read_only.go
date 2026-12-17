package main

import (
	"net/http"
	"strings"
)

// WHATSAPP_READ_ONLY=1 makes the REST API refuse, with 403, every endpoint
// that makes the account send or change something. The personal instance
// (visie-brasil ADR-1002) sets it: nothing is ever sent from that number.
var readOnlyPaths = []string{
	"/api/send", "/api/react", "/api/typing", "/api/mark-read", "/api/archive", "/api/group/",
}

func readOnlyFromEnv() bool { return getEnvBool("WHATSAPP_READ_ONLY", false) }

// readOnlyGuard wraps a handler; off, it returns the handler as it is.
func readOnlyGuard(next http.Handler, on bool) http.Handler {
	if !on {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range readOnlyPaths {
			if r.URL.Path == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(r.URL.Path, p)) {
				http.Error(w, "read-only bridge: this endpoint is off", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
