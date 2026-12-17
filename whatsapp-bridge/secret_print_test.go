package main

import (
	"bytes"
	"strings"
	"testing"
)

// Issue visie-brasil#4: the bridge printed its REST token and the pairing QR
// to stdout, which is the journal. With WHATSAPP_LOG_CONTENT=0 the token
// reaches only its 0600 file and the QR only WHATSAPP_QR_FILE.

const inventedToken = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func TestTokenBannerHoldsNoTokenWhenContentLogIsOff(t *testing.T) {
	var out bytes.Buffer
	writeTokenBanner(&out, inventedToken, 8098, false)
	if strings.Contains(out.String(), inventedToken) {
		t.Fatal("the banner printed the token with WHATSAPP_LOG_CONTENT=0")
	}
	if !strings.Contains(out.String(), tokenFilePath) {
		t.Fatal("the banner does not say where the token is")
	}
}

// The control: the default (content log on) prints the token as upstream did.
func TestTokenBannerHoldsTheTokenByDefault(t *testing.T) {
	var out bytes.Buffer
	writeTokenBanner(&out, inventedToken, 8098, true)
	if !strings.Contains(out.String(), inventedToken) {
		t.Fatal("the default banner lost the token")
	}
}

func TestPairingQRIsNotDrawnWhenContentLogIsOff(t *testing.T) {
	var out bytes.Buffer
	writePairingQR(&out, "2@invented-pairing-code", false)
	if s := out.String(); strings.ContainsRune(s, '█') || strings.ContainsRune(s, '▀') || strings.ContainsRune(s, '▄') || strings.Contains(s, "invented-pairing-code") {
		t.Fatal("the QR was drawn with WHATSAPP_LOG_CONTENT=0")
	}
	var on bytes.Buffer
	writePairingQR(&on, "2@invented-pairing-code", true)
	if !strings.ContainsAny(on.String(), "█▀▄") {
		t.Fatal("the default does not draw the QR")
	}
}
