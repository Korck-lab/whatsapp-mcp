package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// VBM-010: a project bridge is paired by a person who is not at this host.
// While unpaired, the bridge writes the current QR code to WHATSAPP_QR_FILE
// so a page can render it; the file is replaced on each rotation and removed
// once paired or on exit. With the flag unset, nothing is written.

func TestQRFileWritesCodeOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qr.txt")
	q := qrFile{path: path}

	if err := q.write("2@first-code"); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "2@first-code" {
		t.Fatalf("content = %q, want %q", got, "2@first-code")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestQRFileRotationReplacesCode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qr.txt")
	q := qrFile{path: path}
	_ = q.write("2@first-code-that-is-longer")
	if err := q.write("2@second"); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "2@second" {
		t.Fatalf("content = %q, want the second code only", got)
	}
}

func TestQRFileRemoveDeletesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qr.txt")
	q := qrFile{path: path}
	_ = q.write("2@code")
	q.remove()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still there after remove: %v", err)
	}
	q.remove() // a second remove is not an error
}

func TestQRFileUnsetWritesNothing(t *testing.T) {
	var q qrFile // WHATSAPP_QR_FILE unset
	if err := q.write("2@code"); err != nil {
		t.Fatalf("write with no path: %v", err)
	}
	q.remove()
}

// The pairing listener: GET /api/pair-status always, POST /api/pair-phone only
// with WHATSAPP_PAIR_PHONE_API=1, and never once paired.

type fakePairTarget struct {
	jid      string // empty while unpaired
	code     string
	err      error
	phones   []string
	unlinked int
}

func (f *fakePairTarget) unlink(_ context.Context) error {
	f.unlinked++
	f.jid = ""
	return f.err
}

func (f *fakePairTarget) pairedJID() (string, bool) { return f.jid, f.jid != "" }

func (f *fakePairTarget) pairPhone(_ context.Context, phone string) (string, error) {
	f.phones = append(f.phones, phone)
	return f.code, f.err
}

const testPairPort = 8097

func pairingHandler(f *fakePairTarget, phoneEnabled bool) http.Handler {
	return newPairingMux(f, testPairPort, testGroupToken, phoneEnabled)
}

func pairRequest(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, "http://127.0.0.1:8097"+path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Authorization", "Bearer "+testGroupToken)
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPairStatusUnpaired(t *testing.T) {
	rec := serve(pairingHandler(&fakePairTarget{}, false), pairRequest(http.MethodGet, "/api/pair-status", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if got["paired"] != false || got["jid"] != "" {
		t.Fatalf("body = %v, want paired false and empty jid", got)
	}
}

func TestPairStatusPairedNamesTheJID(t *testing.T) {
	f := &fakePairTarget{jid: "5511900001234@s.whatsapp.net"}
	rec := serve(pairingHandler(f, false), pairRequest(http.MethodGet, "/api/pair-status", ""))
	var got map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["paired"] != true || got["jid"] != "5511900001234@s.whatsapp.net" {
		t.Fatalf("body = %v, want paired true with the jid", got)
	}
}

func TestPairStatusNeedsTheToken(t *testing.T) {
	req := pairRequest(http.MethodGet, "/api/pair-status", "")
	req.Header.Del("Authorization")
	rec := serve(pairingHandler(&fakePairTarget{}, true), req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestPairPhoneIsOffByDefault(t *testing.T) {
	f := &fakePairTarget{code: "ABCD-EFGH"}
	rec := serve(pairingHandler(f, false), pairRequest(http.MethodPost, "/api/pair-phone", `{"phone":"5511900001234"}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 with WHATSAPP_PAIR_PHONE_API off", rec.Code)
	}
	if len(f.phones) != 0 {
		t.Fatalf("PairPhone was called with the flag off")
	}
}

func TestPairPhoneReturnsTheCode(t *testing.T) {
	f := &fakePairTarget{code: "ABCD-EFGH"}
	rec := serve(pairingHandler(f, true), pairRequest(http.MethodPost, "/api/pair-phone", `{"phone":"+55 11 90000-1234"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var got map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["code"] != "ABCD-EFGH" {
		t.Fatalf("body = %v, want code ABCD-EFGH", got)
	}
	if len(f.phones) != 1 || f.phones[0] != "5511900001234" {
		t.Fatalf("PairPhone got %v, want digits only 5511900001234", f.phones)
	}
}

func TestPairPhoneRefusedOncePaired(t *testing.T) {
	f := &fakePairTarget{jid: "5511900001234@s.whatsapp.net", code: "ABCD-EFGH"}
	rec := serve(pairingHandler(f, true), pairRequest(http.MethodPost, "/api/pair-phone", `{"phone":"5511900001234"}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 once paired", rec.Code)
	}
	if len(f.phones) != 0 {
		t.Fatalf("PairPhone was called on a paired bridge")
	}
}

func TestPairPhoneRejectsEmptyPhone(t *testing.T) {
	f := &fakePairTarget{code: "ABCD-EFGH"}
	rec := serve(pairingHandler(f, true), pairRequest(http.MethodPost, "/api/pair-phone", `{"phone":"  "}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestPairPhoneOnlyPost(t *testing.T) {
	rec := serve(pairingHandler(&fakePairTarget{}, true), pairRequest(http.MethodGet, "/api/pair-phone", ""))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestPairPhoneUpstreamErrorIsBadGateway(t *testing.T) {
	f := &fakePairTarget{err: errors.New("websocket closed")}
	rec := serve(pairingHandler(f, true), pairRequest(http.MethodPost, "/api/pair-phone", `{"phone":"5511900001234"}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
}

func TestPairingConfigDefaultsOff(t *testing.T) {
	t.Setenv("WHATSAPP_QR_FILE", "")
	t.Setenv("WHATSAPP_PAIR_API_PORT", "")
	t.Setenv("WHATSAPP_PAIR_PHONE_API", "")
	cfg, err := pairingConfigFromEnv()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if cfg.qr.path != "" || cfg.apiPort != 0 || cfg.phoneAPI {
		t.Fatalf("cfg = %+v, want every flag off", cfg)
	}
	if cfg.enabled() {
		t.Fatalf("enabled() with no flag set")
	}
}

func TestPairingConfigReadsTheFlags(t *testing.T) {
	t.Setenv("WHATSAPP_QR_FILE", "/tmp/x/qr.txt")
	t.Setenv("WHATSAPP_PAIR_API_PORT", "8097")
	t.Setenv("WHATSAPP_PAIR_PHONE_API", "1")
	cfg, err := pairingConfigFromEnv()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if cfg.qr.path != "/tmp/x/qr.txt" || cfg.apiPort != 8097 || !cfg.phoneAPI || !cfg.enabled() {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestPairingConfigRejectsBadPort(t *testing.T) {
	t.Setenv("WHATSAPP_PAIR_API_PORT", "port")
	if _, err := pairingConfigFromEnv(); err == nil {
		t.Fatalf("a bad port was accepted")
	}
}

func TestPairPhoneNeedsTheListener(t *testing.T) {
	t.Setenv("WHATSAPP_QR_FILE", "")
	t.Setenv("WHATSAPP_PAIR_API_PORT", "")
	t.Setenv("WHATSAPP_PAIR_PHONE_API", "1")
	if _, err := pairingConfigFromEnv(); err == nil {
		t.Fatalf("WHATSAPP_PAIR_PHONE_API=1 with no WHATSAPP_PAIR_API_PORT was accepted")
	}
}

// POST /api/pair-unlink: the wipe for a wrong account. It logs the device out,
// so the corporate phone no longer lists it.

func TestPairUnlinkLogsOutAPairedBridge(t *testing.T) {
	f := &fakePairTarget{jid: "5511900001234@s.whatsapp.net"}
	rec := serve(pairingHandler(f, false), pairRequest(http.MethodPost, "/api/pair-unlink", ""))
	if rec.Code != http.StatusOK || f.unlinked != 1 {
		t.Fatalf("status = %d, unlinked %d times; want 200 and 1", rec.Code, f.unlinked)
	}
}

func TestPairUnlinkOnUnpairedIsConflict(t *testing.T) {
	f := &fakePairTarget{}
	rec := serve(pairingHandler(f, false), pairRequest(http.MethodPost, "/api/pair-unlink", ""))
	if rec.Code != http.StatusConflict || f.unlinked != 0 {
		t.Fatalf("status = %d, unlinked %d; want 409 and 0", rec.Code, f.unlinked)
	}
}

func TestPairUnlinkOnlyPost(t *testing.T) {
	f := &fakePairTarget{jid: "5511900001234@s.whatsapp.net"}
	rec := serve(pairingHandler(f, false), pairRequest(http.MethodGet, "/api/pair-unlink", ""))
	if rec.Code != http.StatusMethodNotAllowed || f.unlinked != 0 {
		t.Fatalf("status = %d, want 405 and no unlink", rec.Code)
	}
}

// VBM-046: a phone code needs a live login socket. When none comes up in
// time, the caller gets 503 and a clear reason, and no code.
func TestPairPhoneWithNoLiveSocketAnswers503(t *testing.T) {
	f := &fakePairTarget{err: fmt.Errorf("ensure: %w", errSocketNotLive)}
	rec := serve(pairingHandler(f, true), pairRequest(http.MethodPost, "/api/pair-phone", `{"phone":"5511900001234"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "no live WhatsApp socket") {
		t.Fatalf("body = %q, want the reason", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "code\"") {
		t.Fatalf("body = %q carries a code field", rec.Body.String())
	}
}
