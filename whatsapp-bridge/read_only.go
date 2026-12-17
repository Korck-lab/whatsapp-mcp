package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
)

// WHATSAPP_READ_ONLY=1 makes the REST API refuse, with 403, every endpoint
// but the ones named here, which read only. The personal instance
// (visie-brasil ADR-1002) sets it: nothing is ever sent from that number.
// It is an allow-list, so an endpoint added later is closed until named.
var readOnlyAllowed = map[string]bool{
	"/api/health":   true,
	"/api/download": true,
}

// readOnlyFromEnv reads WHATSAPP_READ_ONLY. An unknown value is an error and
// reads as on: a typo never turns sending back on.
func readOnlyFromEnv() (bool, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WHATSAPP_READ_ONLY"))) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	default:
		return true, fmt.Errorf("WHATSAPP_READ_ONLY: unknown value; use 1 or 0")
	}
}

// readOnlyGuard wraps a handler; off, it returns the handler as it is.
func readOnlyGuard(next http.Handler, on bool) http.Handler {
	if !on {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !readOnlyAllowed[r.URL.Path] {
			http.Error(w, "read-only bridge: this endpoint is off", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
