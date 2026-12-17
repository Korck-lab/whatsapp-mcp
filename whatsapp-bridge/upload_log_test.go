package main

import (
	"regexp"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
)

// The media upload response holds the media key, which decrypts the file on
// WhatsApp's servers, the direct path and URL with their tokens, and the file
// hashes. With WHATSAPP_LOG_CONTENT=0 none of it reaches the log; unset, the
// line is the one the bridge always printed.

var logTestUpload = whatsmeow.UploadResponse{
	URL:           "https://mmg.whatsapp.net/v/t62.7118-24/11223344556677_8899?ccb=11-4&oh=01_SecretTokenAbc&oe=6789ABCD&_nc_sid=5e03e0",
	DirectPath:    "/v/t62.7118-24/11223344556677_8899?ccb=11-4&oh=01_SecretTokenAbc&oe=6789ABCD&_nc_sid=5e03e0",
	Handle:        "handle-1234567890123",
	ObjectID:      "object-9876543210987",
	MediaKey:      []byte("MEDIAKEY-0123456789abcdef-SECRET"),
	FileEncSHA256: []byte{0xde, 0xad, 0xbe, 0xef, 0x01},
	FileSHA256:    []byte{0xca, 0xfe, 0xba, 0xbe, 0x02},
	FileLength:    4815162342,
}

func TestUploadLineWithContentIsUnchanged(t *testing.T) {
	// The line fmt.Println("Media uploaded", resp) printed, without its newline.
	want := "Media uploaded {" + logTestUpload.URL + " " + logTestUpload.DirectPath +
		" handle-1234567890123 object-9876543210987" +
		" [77 69 68 73 65 75 69 89 45 48 49 50 51 52 53 54 55 56 57 97 98 99 100 101 102 45 83 69 67 82 69 84]" +
		" [222 173 190 239 1] [202 254 186 190 2] 4815162342 []}"
	if got := uploadLogLine(true, logTestUpload); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestUploadLineWithoutContentHoldsNoKeyTokenHashOrDigitRun(t *testing.T) {
	got := uploadLogLine(false, logTestUpload)
	if !strings.HasPrefix(got, "Media uploaded") {
		t.Fatalf("got %q, want a line that still says the upload happened", got)
	}
	for _, secret := range []string{"MEDIAKEY", "SECRET", "77 69 68", "SecretToken", "oh=", "/v/t62", "mmg.whatsapp", "handle-", "object-", "222 173", "202 254", "4815162342"} {
		if strings.Contains(got, secret) {
			t.Errorf("got %q, holds %q", got, secret)
		}
	}
	if run := regexp.MustCompile(`\d{4,}`).FindString(got); run != "" {
		t.Errorf("got %q, holds the digit run %q", got, run)
	}
}

// TestNoLogCallPrintsAnUploadResponseDirectly fails when a log or print call
// passes a media upload response, or its key, URL, direct path, handle or
// hashes, itself, so WHATSAPP_LOG_CONTENT=0 cannot hold them back. The
// response goes to the log only through uploadLogLine.
//
// Limit: it reads the call text. It knows the names the bridge gives the
// response (resp, uploadResp, uploaded, upload...) and the fields of
// whatsmeow.UploadResponse. The response under another name passes it, and
// so does a call that wraps it in a helper other than uploadLogLine.
func TestNoLogCallPrintsAnUploadResponseDirectly(t *testing.T) {
	uploadArg := regexp.MustCompile(`[(,]\s*(&?\w*\.)?(resp|res|upload|uploaded|uploadResp|uploadResponse|uploadRes|mediaResp|mediaUpload)(\.(URL|DirectPath|Handle|ObjectID|MediaKey|FileEncSHA256|FileSHA256|FileLength|StreamingSidecar))?\s*[,)]|\.(MediaKey|DirectPath|FileEncSHA256|FileSHA256|StreamingSidecar)\s*[,)]`)
	for _, bad := range logCallsMatching(t, uploadArg) {
		t.Errorf("logs a media upload response directly: %s", bad)
	}
}
