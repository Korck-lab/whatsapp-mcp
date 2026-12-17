package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A message's text is the account holder's correspondents' text. With
// WHATSAPP_LOG_CONTENT=0 no log line may carry it; unset, the bridge logs as
// it always did.

var logTestTime = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)

const logTestSecret = "texto-que-nao-pode-ir-ao-journal"

func TestLogContentDefaultsOn(t *testing.T) {
	t.Setenv("WHATSAPP_LOG_CONTENT", "")
	if on, warning := logContentFromEnv(); !on || warning != "" {
		t.Fatalf("unset WHATSAPP_LOG_CONTENT must keep content in the log (production unchanged), got %v %q", on, warning)
	}
}

func TestLogContentZeroTurnsItOff(t *testing.T) {
	t.Setenv("WHATSAPP_LOG_CONTENT", "0")
	if on, _ := logContentFromEnv(); on {
		t.Fatal("WHATSAPP_LOG_CONTENT=0 must turn content off")
	}
}

// A typo must not put text back in the journal in silence.
func TestLogContentUnknownValueIsReported(t *testing.T) {
	t.Setenv("WHATSAPP_LOG_CONTENT", "O")
	on, warning := logContentFromEnv()
	if !on {
		t.Fatal("an unknown value keeps the default, on")
	}
	if !strings.Contains(warning, `"O"`) {
		t.Fatalf("an unknown value must be reported, got warning %q", warning)
	}
}

func TestLogLevelDefaultsToDebug(t *testing.T) {
	t.Setenv("WHATSAPP_LOG_LEVEL", "")
	if got, _ := logLevelFromEnv(); got != "DEBUG" {
		t.Fatalf("level = %q, want DEBUG", got)
	}
}

func TestLogLevelReadsInfo(t *testing.T) {
	t.Setenv("WHATSAPP_LOG_LEVEL", "info")
	if got, _ := logLevelFromEnv(); got != "INFO" {
		t.Fatalf("level = %q, want INFO", got)
	}
}

func TestLogLevelUnknownFallsBackToDebugAndSaysSo(t *testing.T) {
	t.Setenv("WHATSAPP_LOG_LEVEL", "LOUD")
	got, warning := logLevelFromEnv()
	if got != "DEBUG" {
		t.Fatalf("level = %q, want DEBUG", got)
	}
	if !strings.Contains(warning, "LOUD") {
		t.Fatalf("an unknown level must be reported, got warning %q", warning)
	}
}

func TestStoredMessageLineWithContentIsUnchanged(t *testing.T) {
	got := storedMessageLogLine(true, logTestTime, "MSGID1", "5511000000001@s.whatsapp.net", "5511000000002@s.whatsapp.net", "", "", "oi")
	want := "Stored message: [2026-12-17 09:30:00] 5511000000001@s.whatsapp.net -> 5511000000002@s.whatsapp.net: oi"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	gotMedia := storedMessageLogLine(true, logTestTime, "MSGID1", "s@x", "c@x", "image", "a.jpg", "legenda")
	wantMedia := "Stored message: [2026-12-17 09:30:00] s@x -> c@x: [image: a.jpg] legenda"
	if gotMedia != wantMedia {
		t.Fatalf("got  %q\nwant %q", gotMedia, wantMedia)
	}
}

func TestStoredMessageLineWithoutContentHasIdsChatAndTimeOnly(t *testing.T) {
	got := storedMessageLogLine(false, logTestTime, "MSGID1", "5511000000001@s.whatsapp.net", "120363000000000000@g.us", "image", "contrato-cliente.pdf", logTestSecret)
	want := "Stored message: [2026-12-17 09:30:00] id=MSGID1 chat=120363000000000000@g.us"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestReceivedMessageLineWithContentIsUnchanged(t *testing.T) {
	if got, want := receivedMessageLogLine(true, "2026-12-17 09:30:00", "←", "MSGID1", "s@x", "c@x", "", "", "oi"), "[2026-12-17 09:30:00] ← s@x: oi"; got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if got, want := receivedMessageLogLine(true, "2026-12-17 09:30:00", "→", "MSGID1", "s@x", "c@x", "image", "a.jpg", "x"), "[2026-12-17 09:30:00] → s@x: [image: a.jpg] x"; got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if got := receivedMessageLogLine(true, "2026-12-17 09:30:00", "←", "MSGID1", "s@x", "c@x", "", "", ""); got != "" {
		t.Fatalf("an empty text message logs nothing today, got %q", got)
	}
}

func TestReceivedMessageLineWithoutContentHasIdsChatAndTimeOnly(t *testing.T) {
	got := receivedMessageLogLine(false, "2026-12-17 09:30:00", "←", "MSGID1", "5511000000001@s.whatsapp.net", "120363000000000000@g.us", "document", "contrato-cliente.pdf", logTestSecret)
	want := "[2026-12-17 09:30:00] ← id=MSGID1 chat=120363000000000000@g.us"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestHistoryContentLineIsSkippedWithoutContent(t *testing.T) {
	if got := historyContentLogLine(false, logTestSecret, "image"); got != "" {
		t.Fatalf("WHATSAPP_LOG_CONTENT=0 must skip the content line, got %q", got)
	}
	if got, want := historyContentLogLine(true, "oi", "image"), "Message content: oi, Media Type: image"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// TestNoLogCallPrintsMessageTextDirectly fails when a log or print call in
// the bridge passes a message's text itself, so WHATSAPP_LOG_CONTENT=0 cannot
// hold it back. Text goes to the log only through the *LogLine helpers in
// log_privacy.go.
//
// Limit: it reads the call text, not the data flow. It knows the names the
// bridge gives a message's text (content, quotedContent, caption, text) and
// the fmt, log and logger calls. Text under another name, or a call through
// another logger, passes it.
func TestNoLogCallPrintsMessageTextDirectly(t *testing.T) {
	logCall := regexp.MustCompile(`\b(fmt\.Print(f|ln)?|log\.Print(f|ln)?|logger\.(Infof|Debugf|Warnf|Errorf))\(`)
	textArg := regexp.MustCompile(`[(,]\s*(content|quotedContent|caption|text)\s*[,)]`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "log_privacy.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := string(src)
		for _, loc := range logCall.FindAllStringIndex(text, -1) {
			call := wholeCall(text, loc[1]-1)
			if textArg.MatchString(topLevelArgs(call)) {
				line := strings.Count(text[:loc[0]], "\n") + 1
				t.Errorf("%s:%d logs message text directly: %s", f, line, call)
			}
		}
	}
}

// wholeCall returns the call from the "(" at open to its matching ")", so an
// argument list that spans lines is read whole.
func wholeCall(src string, open int) string {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return src[open : i+1]
			}
		}
	}
	return src[open:]
}

// topLevelArgs keeps the call's own argument list and blanks every nested
// call, so text handed to a *LogLine helper is not read as logged directly.
func topLevelArgs(call string) string {
	var b strings.Builder
	depth := 0
	for _, r := range call {
		switch r {
		case '(':
			depth++
			if depth == 1 {
				b.WriteRune(r)
			}
		case ')':
			if depth == 1 {
				b.WriteRune(r)
			}
			depth--
		default:
			if depth == 1 {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// A contact or group name on the Corporate WhatsApp is a third party's
// personal data, as is a phone number. With WHATSAPP_LOG_CONTENT=0 no log line
// may carry either; unset, the bridge logs as it always did.

const logTestName = "Maria Cliente da Silva"

func TestNameLineWithContentIsUnchanged(t *testing.T) {
	got := nameLogLine(true, "Using group name: %s", "Obra Centro")
	if want := "Using group name: Obra Centro"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestNameLineIsSkippedWithoutContent(t *testing.T) {
	if got := nameLogLine(false, "Using contact name: %s", logTestName); got != "" {
		t.Fatalf("WHATSAPP_LOG_CONTENT=0 must skip a line that names a contact, got %q", got)
	}
}

// TestNoLogCallPrintsANameDirectly fails when a log or print call passes a
// contact or group name itself, so WHATSAPP_LOG_CONTENT=0 cannot hold it back.
// A name goes to the log only through nameLogLine.
//
// Limit: as TestNoLogCallPrintsMessageTextDirectly, it reads the call text.
// It knows the names the bridge gives a display name (name, pushName,
// existingName, localName, displayName, convName, groupName) and the whatsmeow
// fields that hold one (PushName, FullName, FirstName, BusinessName, Name,
// DisplayName, Subject).
func TestNoLogCallPrintsANameDirectly(t *testing.T) {
	nameArg := regexp.MustCompile(`[(,]\s*(name|pushName|existingName|localName|displayName|convName|groupName|[\w.]+\.(PushName|FullName|FirstName|BusinessName|Name|DisplayName|Subject))\s*[,)]`)
	for _, bad := range logCallsMatching(t, nameArg) {
		t.Errorf("logs a name directly: %s", bad)
	}
}

// logCallsMatching returns "file:line: call" for each log or print call in the
// bridge whose own arguments match arg. Nested calls are blanked, so a value
// handed to a log_privacy.go helper does not count.
func logCallsMatching(t *testing.T, arg *regexp.Regexp) []string {
	t.Helper()
	logCall := regexp.MustCompile(`\b(fmt\.Print(f|ln)?|log\.Print(f|ln)?|logger\.(Infof|Debugf|Warnf|Errorf))\(`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "log_privacy.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := string(src)
		for _, loc := range logCall.FindAllStringIndex(text, -1) {
			call := wholeCall(text, loc[1]-1)
			if arg.MatchString(topLevelArgs(call)) {
				line := strings.Count(text[:loc[0]], "\n") + 1
				found = append(found, f+":"+strconv.Itoa(line)+": "+call)
			}
		}
	}
	return found
}

const logTestPhone = "5511987654321"

func TestIDWithContentIsUnchanged(t *testing.T) {
	for _, id := range []string{logTestPhone + "@s.whatsapp.net", logTestPhone, "120363000000000000@g.us"} {
		if got := redactID(true, id); got != id {
			t.Fatalf("redactID(true, %q) = %q, want it unchanged", id, got)
		}
	}
}

// Without content a phone number never reaches the log: a user JID, a JID
// with a device, a bare number, and an old group id that holds its creator's
// number. Each becomes a tag that stays the same within the run, so two
// lines about one chat can still be matched.
func TestIDWithoutContentHidesThePhoneNumber(t *testing.T) {
	for _, id := range []string{
		logTestPhone + "@s.whatsapp.net",
		logTestPhone + ":12@s.whatsapp.net",
		logTestPhone,
		"+" + logTestPhone,
		logTestPhone + "-1600000000@g.us",
	} {
		got := redactID(false, id)
		if strings.Contains(got, "987654321") || got == "" {
			t.Errorf("redactID(false, %q) = %q, want no phone number and a tag", id, got)
		}
		if again := redactID(false, id); again != got {
			t.Errorf("redactID(false, %q) is not stable: %q then %q", id, got, again)
		}
	}
	if redactID(false, "5511000000001@s.whatsapp.net") == redactID(false, "5511000000002@s.whatsapp.net") {
		t.Error("two numbers must get two tags")
	}
	if got, want := redactID(false, logTestPhone+"@s.whatsapp.net"), "@s.whatsapp.net"; !strings.HasSuffix(got, want) {
		t.Errorf("the server stays readable: got %q", got)
	}
}

// An id that is not a phone number stays as it is: a group, a LID, a
// broadcast list, and nothing.
func TestIDWithoutContentKeepsIdsThatAreNotPhoneNumbers(t *testing.T) {
	for _, id := range []string{"120363000000000000@g.us", "123456789012345@lid", "status@broadcast", ""} {
		if got := redactID(false, id); got != id {
			t.Errorf("redactID(false, %q) = %q, want it unchanged", id, got)
		}
	}
}

func TestMessageLinesWithoutContentHideADirectChatsNumber(t *testing.T) {
	dm := logTestPhone + "@s.whatsapp.net"
	for _, got := range []string{
		storedMessageLogLine(false, logTestTime, "MSGID1", logTestPhone, dm, "", "", logTestSecret),
		receivedMessageLogLine(false, "2026-12-17 09:30:00", "←", "MSGID1", logTestPhone, dm, "", "", logTestSecret),
	} {
		if strings.Contains(got, "987654321") || !strings.Contains(got, "id=MSGID1") {
			t.Errorf("want the message id and no phone number, got %q", got)
		}
	}
}

// TestNoLogCallPrintsAPhoneNumberDirectly fails when a log or print call
// passes a JID or a phone number itself, so WHATSAPP_LOG_CONTENT=0 cannot
// hold it back. An id goes to the log only through logID.
//
// Limit: it reads the call text. It knows the names the bridge gives a JID
// or a number (chatJID, jid, sender, recipientJID, pn, ...). An error value
// that quotes a JID passes it.
func TestNoLogCallPrintsAPhoneNumberDirectly(t *testing.T) {
	idArg := regexp.MustCompile(`[(,]\s*(chatJID|rawChatJID|jid|chat|alt|pn|lid|userLID|recipientJID|recipient|sender|fromJID|sourceJID|groupJID|mention|source|req\.ChatJID|req\.CopyFrom|req\.Recipient|info\.JID|v\.JID|payload\.Sender)(\.\w+)?\s*[,)]`)
	for _, bad := range logCallsMatching(t, idArg) {
		t.Errorf("logs a JID or number directly: %s", bad)
	}
}
