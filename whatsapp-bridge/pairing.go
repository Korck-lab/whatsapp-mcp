package main

// VBM-010: pairing a bridge from a distance.
//
// A project bridge can be paired by a person who is not at this host. Three
// env flags, all OFF by default, so a bridge without them behaves as before:
//
//   WHATSAPP_QR_FILE=<path>      while unpaired, the current QR code string is
//                                written to <path>, mode 0600, replaced on each
//                                rotation, and removed once paired or on exit.
//   WHATSAPP_PAIR_API_PORT=<n>   a loopback listener on 127.0.0.1:<n>, up while
//                                the bridge runs, with GET /api/pair-status:
//                                {"paired": bool, "jid": "<user>@s.whatsapp.net"}.
//                                The REST API starts only after pairing, so the
//                                pairing calls need their own listener.
//   WHATSAPP_PAIR_PHONE_API=1    adds POST /api/pair-phone {"phone": "<E.164 digits>"}
//                                on that listener. It asks WhatsApp for the
//                                8-character phone-number pairing code and
//                                returns it to the caller only. The code is
//                                never logged. Refused (409) once paired.
//
// The listener also has POST /api/pair-unlink: it logs the paired device out
// (whatsmeow Logout), so the phone no longer lists it. It is the first step of
// a wipe when the wrong account was paired. 409 while unpaired.
//
// The listener uses the bridge's bearer token and loopback Host allow-list
// (withAuth, auth.go), like every other /api/* route.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// qrFile writes the current QR code for a page to render. A zero qrFile (no
// path) does nothing, which is the default.
type qrFile struct{ path string }

// write replaces the file atomically: a temp file in the same directory, mode
// 0600, renamed over the old one, so a reader never sees half a code.
func (q qrFile) write(code string) error {
	if q.path == "" {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(q.path), ".qr-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(code); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), q.path)
}

// remove deletes the file. A missing file is not an error.
func (q qrFile) remove() {
	if q.path == "" {
		return
	}
	_ = os.Remove(q.path)
}

// pairTarget is what the pairing listener needs from the WhatsApp client.
type pairTarget interface {
	// pairedJID returns the paired account, or ok=false while unpaired.
	pairedJID() (jid string, ok bool)
	// pairPhone asks WhatsApp for a phone-number pairing code.
	pairPhone(ctx context.Context, phone string) (code string, err error)
	// unlink logs the paired device out, so the phone no longer lists it.
	unlink(ctx context.Context) error
}

// newPairingMux builds the pairing listener's routes, behind withAuth.
func newPairingMux(target pairTarget, port int, token string, phoneEnabled bool) *http.ServeMux {
	allowedHosts := buildAllowedHosts(port)
	mux := http.NewServeMux()

	mux.HandleFunc("/api/pair-status", withAuth(token, allowedHosts, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		jid, paired := target.pairedJID()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"paired": paired, "jid": jid})
	}))

	mux.HandleFunc("/api/pair-unlink", withAuth(token, allowedHosts, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, paired := target.pairedJID(); !paired {
			http.Error(w, "not paired", http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := target.unlink(ctx); err != nil {
			http.Error(w, "unlink failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"unlinked": true})
	}))

	if !phoneEnabled {
		return mux
	}

	mux.HandleFunc("/api/pair-phone", withAuth(token, allowedHosts, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, paired := target.pairedJID(); paired {
			http.Error(w, "already paired", http.StatusConflict)
			return
		}
		var req struct {
			Phone string `json:"phone"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		phone := digitsOnly(req.Phone)
		if phone == "" {
			http.Error(w, "phone is required", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		code, err := target.pairPhone(ctx, phone)
		if errors.Is(err, errSocketNotLive) {
			// VBM-046: no login socket came up in time. Nothing was asked
			// of WhatsApp, so the caller may simply try again.
			http.Error(w, "pairing code request failed: "+errSocketNotLive.Error(), http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			// The error names the failure, never the code: there is none.
			http.Error(w, "pairing code request failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		// The code goes to this caller only. It is never logged.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]string{"code": code})
	}))
	return mux
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// pairingConfig is the three VBM-010 flags. The zero value is "all off".
type pairingConfig struct {
	qr       qrFile
	apiPort  int  // 0: no pairing listener
	phoneAPI bool // POST /api/pair-phone on the listener
}

func (c pairingConfig) enabled() bool {
	return c.qr.path != "" || c.apiPort != 0
}

func pairingConfigFromEnv() (pairingConfig, error) {
	var cfg pairingConfig
	cfg.qr.path = strings.TrimSpace(os.Getenv("WHATSAPP_QR_FILE"))
	if p := strings.TrimSpace(os.Getenv("WHATSAPP_PAIR_API_PORT")); p != "" {
		v, err := strconv.Atoi(p)
		if err != nil || v < 1 || v > 65535 {
			return cfg, fmt.Errorf("invalid WHATSAPP_PAIR_API_PORT=%q, must be 1-65535", p)
		}
		cfg.apiPort = v
	}
	cfg.phoneAPI = getEnvBool("WHATSAPP_PAIR_PHONE_API", false)
	if cfg.phoneAPI && cfg.apiPort == 0 {
		return cfg, fmt.Errorf("WHATSAPP_PAIR_PHONE_API=1 needs WHATSAPP_PAIR_API_PORT")
	}
	return cfg, nil
}

// clientPairTarget adapts the whatsmeow client to pairTarget. loop is the
// pairing loop that owns the login socket; nil once paired.
type clientPairTarget struct {
	c    *whatsmeow.Client
	loop *pairingLoop
}

// pairPhoneLiveWait is the part of the request's time spent waiting for a
// live, fresh login socket before the code is asked.
const pairPhoneLiveWait = 20 * time.Second

func (t clientPairTarget) pairedJID() (string, bool) {
	if t.c == nil || t.c.Store == nil || t.c.Store.ID == nil {
		return "", false
	}
	return t.c.Store.ID.ToNonAD().String(), true
}

func (t clientPairTarget) unlink(ctx context.Context) error {
	return t.c.Logout(ctx)
}

// pairPhone asks for the code only on a live login socket (VBM-046): PairPhone
// on a closed socket can never pair.
func (t clientPairTarget) pairPhone(ctx context.Context, phone string) (string, error) {
	if t.loop != nil {
		wctx, cancel := context.WithTimeout(ctx, pairPhoneLiveWait)
		err := t.loop.ensureFresh(wctx)
		cancel()
		if err != nil {
			return "", err
		}
	} else if !t.c.IsConnected() {
		return "", errSocketNotLive
	}
	return t.c.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
}

// startPairingServer runs the pairing listener on loopback for the life of
// the process. It logs the address, never a code.
func startPairingServer(target pairTarget, cfg pairingConfig, token string, logger waLog.Logger) {
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.apiPort)
	server := &http.Server{
		Addr:         addr,
		Handler:      newPairingMux(target, cfg.apiPort, token, cfg.phoneAPI),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 40 * time.Second,
	}
	logger.Infof("Pairing listener on %s (pair-phone: %v)", addr, cfg.phoneAPI)
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Errorf("Pairing listener error: %v", err)
		}
	}()
}
