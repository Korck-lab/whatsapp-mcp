package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waLog "go.mau.fi/whatsmeow/util/log"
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

// A contact or group name on a business account is a third party's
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
// DisplayName, Subject) and their protobuf getters (GetPushname, ...).
func TestNoLogCallPrintsANameDirectly(t *testing.T) {
	nameArg := regexp.MustCompile(`[(,]\s*(name|pushName|existingName|localName|displayName|convName|groupName|[\w.]+\.(Get)?(PushName|Pushname|FullName|FirstName|BusinessName|Name|DisplayName|Subject))\s*[,)]`)
	for _, bad := range logCallsMatching(t, nameArg) {
		t.Errorf("logs a name directly: %s", bad)
	}
}

// logCallsMatching returns "file:line: call" for each log or print call in the
// bridge whose own arguments match arg. Nested calls are blanked, so a value
// handed to a log_privacy.go helper does not count.
func logCallsMatching(t *testing.T, arg *regexp.Regexp) []string {
	t.Helper()
	return callsMatching(t, logCall, arg)
}

// printCall is a print that writes to stdout as it is: privateLogger does not
// see it. logCall is a print or a call on the bridge's logger.
const printCallNames = `fmt\.Print(f|ln)?|log\.Print(f|ln)?`

var (
	printCall = regexp.MustCompile(`\b(` + printCallNames + `)\(`)
	logCall   = regexp.MustCompile(`\b(` + printCallNames + `|logger\.(Infof|Debugf|Warnf|Errorf))\(`)
)

func callsMatching(t *testing.T, logCall, arg *regexp.Regexp) []string {
	t.Helper()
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

const logTestLID = "123456789012345"

// A LID is a stable id of one person, as personal as a phone number. Without
// content it becomes "lid#<tag>": no digits of the LID and no "@lid", so a
// count of "@lid" in the journal stays 0. The tag is stable within the run,
// one per LID whatever the device, and never the tag of a phone number.
func TestIDWithoutContentHidesALID(t *testing.T) {
	plain := redactID(false, logTestLID+"@lid")
	for _, id := range []string{logTestLID + "@lid", logTestLID + ":7@lid", logTestLID + ".0:7@lid", logTestLID + "@hosted.lid"} {
		got := redactID(false, id)
		if strings.Contains(got, "456789012") || strings.Contains(got, "@lid") || !strings.HasPrefix(got, "lid#") {
			t.Errorf("redactID(false, %q) = %q, want a lid# tag with no LID digits and no @lid", id, got)
		}
		if again := redactID(false, id); again != got {
			t.Errorf("redactID(false, %q) is not stable: %q then %q", id, got, again)
		}
	}
	if dev := redactID(false, logTestLID+":7@lid"); dev != plain {
		t.Errorf("one LID, one tag: %q vs %q", dev, plain)
	}
	if redactID(false, "100000000000001@lid") == redactID(false, "100000000000002@lid") {
		t.Error("two LIDs must get two tags")
	}
	if got := redactID(true, logTestLID+"@lid"); got != logTestLID+"@lid" {
		t.Errorf("with content a LID is unchanged, got %q", got)
	}
}

// An id that is not a person stays as it is: a group, a broadcast list, a
// newsletter, and nothing.
func TestIDWithoutContentKeepsIdsThatAreNotAPerson(t *testing.T) {
	for _, id := range []string{"120363000000000000@g.us", "status@broadcast", "120363000000000001@newsletter", ""} {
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

// TestNoPrintCallPrintsAnErrorDirectly fails when a fmt or log print passes an
// error value itself. An error is text built before the call, and it can quote
// a phone or LID JID ("... for <lid>@lid: ..."), so it goes to the log only
// through logText. logger.* calls are left out: privateLogger redacts them.
func TestNoPrintCallPrintsAnErrorDirectly(t *testing.T) {
	errArg := regexp.MustCompile(`[(,]\s*(e|err\w*|\w+Err|\w+Error)(\.Error\(\))?\s*[,)]`)
	for _, bad := range callsMatching(t, printCall, errArg) {
		t.Errorf("prints an error directly: %s", bad)
	}
}

func TestIDWithoutContentHidesANumberWithNoUserPart(t *testing.T) {
	if got := redactID(false, "@"+logTestPhone); strings.Contains(got, "987654321") {
		t.Fatalf("got %q, want no phone number", got)
	}
}

func TestIDWithoutContentGivesOneTagPerNumber(t *testing.T) {
	plain := redactID(false, logTestPhone+"@s.whatsapp.net")
	if agent := redactID(false, logTestPhone+".0:3@s.whatsapp.net"); agent != plain {
		t.Fatalf("an agent and device JID must get the number's tag: %q vs %q", agent, plain)
	}
}

// A line built before it is logged - a status, an error, a media path - can
// hold a number the call-text guards cannot see.
func TestTextWithoutContentHidesEveryPhoneJID(t *testing.T) {
	in := "Error decrypting message ABC from " + logTestPhone + ":3@s.whatsapp.net in 120363000000000000@g.us via 123456789012345@lid; " +
		"store/" + logTestPhone + "@s.whatsapp.net/image.jpg; group " + logTestPhone + "-1600000000@g.us"
	got := redactText(false, in)
	if strings.Contains(got, "987654321") {
		t.Fatalf("got %q, want no phone number", got)
	}
	if strings.Contains(got, "456789012") || strings.Contains(got, "@lid") {
		t.Fatalf("got %q, want no LID", got)
	}
	for _, keep := range []string{"Error decrypting message ABC from ", "120363000000000000@g.us", " via lid#", "/image.jpg"} {
		if !strings.Contains(got, keep) {
			t.Errorf("got %q, want it to keep %q", got, keep)
		}
	}
	if same := redactText(true, in); same != in {
		t.Fatalf("with content the text is unchanged, got %q", same)
	}
}

// Every server a person's JID can carry, with and without a device, inside a
// built text: none of its digits and no "@lid" may stay.
func TestTextWithoutContentHidesEveryUserJIDServer(t *testing.T) {
	for _, server := range []string{"s.whatsapp.net", "c.us", "hosted", "lid", "hosted.lid", "msgr", "interop"} {
		for _, user := range []string{logTestLID, logTestLID + ":7", logTestLID + ".0:7"} {
			in := "Unavailable message ABC from " + user + "@" + server + " in 120363000000000000@g.us (type: \"\")"
			got := redactText(false, in)
			if strings.Contains(got, "456789012") || strings.Contains(got, "@lid") {
				t.Errorf("redactText(false, %q) = %q, want no user id", in, got)
			}
			if !strings.Contains(got, " in 120363000000000000@g.us (type:") {
				t.Errorf("redactText(false, %q) = %q, want the rest kept", in, got)
			}
			if strings.HasSuffix(server, "lid") != strings.Contains(got, "from lid#") {
				t.Errorf("redactText(false, %q) = %q, want a lid# tag for a LID and only for it", in, got)
			}
		}
	}
}

// whatsmeow names a person by Signal address too, with no "@": "<pn>",
// "<lid>_1", "<pn>_128", "<lid>_129", each maybe with ":<device>" (store.go
// "Migrated %d sessions ... from %s to %s", send.go "no session with %s").
// Without content each becomes the tag its JID gets; a date, a time, a short
// number, a group and a hex id stay.
func TestTextWithoutContentHidesSignalAddresses(t *testing.T) {
	pn := strings.TrimSuffix(redactID(false, logTestPhone+"@s.whatsapp.net"), "@s.whatsapp.net")
	lid := redactID(false, logTestLID+"@lid")
	for in, want := range map[string]string{
		"from " + logTestPhone + " to " + logTestLID + "_1":            "from " + pn + " to " + lid,
		"no session with " + logTestLID + "_1:0":                       "no session with " + lid,
		"no session with " + logTestPhone + ":3":                       "no session with " + pn,
		"hosted " + logTestPhone + "_128 and " + logTestLID + "_129:2": "hosted " + pn + " and " + lid,
	} {
		if got := redactText(false, in); got != want {
			t.Errorf("redactText(false, %q) = %q, want %q", in, got, want)
		}
	}
	keep := "at 2026-12-17 09:30:00 attempt 2/3 id=3EB0123456789012345 in 120363000000000000@g.us size 1024"
	if got := redactText(false, keep); got != keep {
		t.Errorf("redactText(false, %q) = %q, want it unchanged", keep, got)
	}
}

type recordedLog struct{ lines *[]string }

func (r recordedLog) Warnf(m string, a ...any) {
	*r.lines = append(*r.lines, "WARN "+fmt.Sprintf(m, a...))
}
func (r recordedLog) Errorf(m string, a ...any) {
	*r.lines = append(*r.lines, "ERROR "+fmt.Sprintf(m, a...))
}
func (r recordedLog) Infof(m string, a ...any) {
	*r.lines = append(*r.lines, "INFO "+fmt.Sprintf(m, a...))
}
func (r recordedLog) Debugf(m string, a ...any) {
	*r.lines = append(*r.lines, "DEBUG "+fmt.Sprintf(m, a...))
}
func (r recordedLog) Sub(string) waLog.Logger { return r }

// whatsmeow logs through the logger the bridge hands it, and its own lines
// name JIDs ("Error decrypting message %s from %s") and, at DEBUG, push names.
func TestPrivateLoggerWithoutContentRedactsAndDropsDebug(t *testing.T) {
	var lines []string
	l := privateLogger(recordedLog{&lines}, false).Sub("Client")
	l.Warnf("Error decrypting message %s from %s", "ABC", logTestPhone+":3@s.whatsapp.net")
	l.Infof("Got %d receipts in %s", 2, "120363000000000000@g.us")
	l.Debugf("push name of %s is %s", logTestPhone+"@s.whatsapp.net", logTestName)
	if len(lines) != 2 {
		t.Fatalf("want the WARN and INFO lines and no DEBUG, got %q", lines)
	}
	if strings.Contains(lines[0], "987654321") || !strings.HasPrefix(lines[0], "WARN Error decrypting message ABC from pn#") {
		t.Errorf("got %q", lines[0])
	}
	if lines[1] != "INFO Got 2 receipts in 120363000000000000@g.us" {
		t.Errorf("got %q", lines[1])
	}
}

// whatsmeow's "Unavailable message %s from %s (type: %q)" (message.go, WARN)
// names the sender by LID: info.SourceString() is "<sender> in <chat>".
func TestPrivateLoggerWithoutContentHidesALIDSender(t *testing.T) {
	var lines []string
	l := privateLogger(recordedLog{&lines}, false).Sub("Client")
	l.Warnf("Unavailable message %s from %s (type: %q)", "ABC", logTestLID+":7@lid in 120363000000000000@g.us", "")
	if len(lines) != 1 || strings.Contains(lines[0], "456789012") || strings.Contains(lines[0], "@lid") ||
		!strings.HasPrefix(lines[0], "WARN Unavailable message ABC from lid#") {
		t.Fatalf("got %q, want the line with a lid# tag and no LID", lines)
	}
}

// whatsmeow's store logs a PN-to-LID session move at INFO with both Signal
// addresses (store/sqlstore/store.go "Migrated %d sessions ...").
func TestPrivateLoggerWithoutContentHidesSignalAddresses(t *testing.T) {
	var lines []string
	l := privateLogger(recordedLog{&lines}, false).Sub("Database")
	l.Infof("Migrated %d sessions, %d identity keys and %d sender keys from %s to %s", 1, 1, 0, logTestPhone, logTestLID+"_1")
	if len(lines) != 1 || strings.Contains(lines[0], "987654321") || strings.Contains(lines[0], "456789012") ||
		!strings.Contains(lines[0], "from pn#") || !strings.Contains(lines[0], " to lid#") {
		t.Fatalf("got %q, want both addresses as tags", lines)
	}
}

func TestPrivateLoggerWithContentIsTheSameLogger(t *testing.T) {
	var lines []string
	base := recordedLog{&lines}
	if l := privateLogger(base, true); l != waLog.Logger(base) {
		t.Fatalf("with content the logger must be the one given, got %T", l)
	}
}

// TestEveryLoggerIsPrivate fails when the bridge makes a logger that does not
// go through privateLogger, so whatsmeow's own lines would bypass
// WHATSAPP_LOG_CONTENT=0.
func TestEveryLoggerIsPrivate(t *testing.T) {
	made := regexp.MustCompile(`waLog\.Stdout\(`)
	wrapped := regexp.MustCompile(`privateLogger\(waLog\.Stdout\(`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m, w := len(made.FindAll(src, -1)), len(wrapped.FindAll(src, -1)); m != w {
			t.Errorf("%s: %d loggers made, %d through privateLogger", f, m, w)
		}
	}
}

// "Message sent to <recipient>" holds the recipient as the caller wrote it,
// often a bare number that redactText cannot find.
func TestSendStatusLineWithoutContentHasNoRecipient(t *testing.T) {
	if got := sendStatusLogLine(false, true, "Message sent to "+logTestPhone); got != `← /api/send success=true status="sent"` {
		t.Fatalf("got %q", got)
	}
	if got := sendStatusLogLine(false, false, "Error sending message: x to "+logTestPhone+"@s.whatsapp.net"); strings.Contains(got, "987654321") || !strings.Contains(got, "success=false") {
		t.Fatalf("got %q", got)
	}
	want := `← /api/send success=true status="Message sent to ` + logTestPhone + `"`
	if got := sendStatusLogLine(true, true, "Message sent to "+logTestPhone); got != want {
		t.Fatalf("with content unchanged: got %q want %q", got, want)
	}
}

// The media upload response: uploadLogLine says why it stays out of the log.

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
// passes a media upload response, a pointer to it, or one of its secret
// fields itself, so WHATSAPP_LOG_CONTENT=0 cannot hold them back. The
// response goes to the log only through uploadLogLine. It reads more calls
// than logCall: fmt.Fprint*, log.Fatal* and log.Panic*, and any method of a
// variable whose name ends in "log" or "logger" (logger, dbLog, ...).
//
// Limit: it reads the call text. It knows the name the bridge gives the
// response (resp, also the send response's name, which it flags as well) and
// the secret fields of whatsmeow.UploadResponse. The response under another
// name, or wrapped in another helper, passes it.
func TestNoLogCallPrintsAnUploadResponseDirectly(t *testing.T) {
	anyLogCall := regexp.MustCompile(`\b(fmt\.(Fp|P)rint(f|ln)?|log\.(Print|Fatal|Panic)(f|ln)?|\w*([lL]og|[lL]ogger)\.(Debug|Info|Warn|Error)f?)\(`)
	uploadArg := regexp.MustCompile(`[(,]\s*&?(resp|uploadResp)\s*[,)]|\.(URL|DirectPath|MediaKey|FileEncSHA256|FileSHA256|StreamingSidecar)\s*[,)]`)
	for _, bad := range callsMatching(t, anyLogCall, uploadArg) {
		t.Errorf("logs a media upload response directly: %s", bad)
	}
}
