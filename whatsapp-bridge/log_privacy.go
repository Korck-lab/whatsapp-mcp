package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Message text, a contact or group name and a phone number in the log are
// the account's correspondents' personal data in the journal. Two env flags
// control it; both default to the old behavior.
//
//   WHATSAPP_LOG_CONTENT=0  log a message by its id, chat and time only; skip
//                           a line that names a contact or group; log a phone
//                           number or a LID only as a per-run tag
//                           (redactID), also in an error and in whatsmeow's
//                           own lines, whose DEBUG lines are dropped
//                           (privateLogger); log a media upload with no
//                           key, URL, path or hash (uploadLogLine).
//                           Unset or 1: everything is logged as before.
//   WHATSAPP_LOG_LEVEL      DEBUG (default), INFO, WARN or ERROR for the
//                           client logger. An unknown value falls back to
//                           DEBUG, and the bridge logs that it did.

// logContentFromEnv reads WHATSAPP_LOG_CONTENT. Default on. It returns a
// warning to log when the value was not a known boolean, so a typo that keeps
// the text in the log is seen.
func logContentFromEnv() (on bool, warning string) {
	raw := os.Getenv("WHATSAPP_LOG_CONTENT")
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "1", "true", "yes", "on", "0", "false", "no", "off":
		return getEnvBool("WHATSAPP_LOG_CONTENT", true), ""
	}
	return true, fmt.Sprintf("WHATSAPP_LOG_CONTENT=%q is not 0 or 1; message text stays in the log", raw)
}

// logLevelFromEnv reads WHATSAPP_LOG_LEVEL. It returns the level, and a
// warning to log when the value was not a known level.
func logLevelFromEnv() (level, warning string) {
	raw := strings.TrimSpace(os.Getenv("WHATSAPP_LOG_LEVEL"))
	if raw == "" {
		return "DEBUG", ""
	}
	switch upper := strings.ToUpper(raw); upper {
	case "DEBUG", "INFO", "WARN", "ERROR":
		return upper, ""
	}
	return "DEBUG", fmt.Sprintf("WHATSAPP_LOG_LEVEL=%q is not DEBUG, INFO, WARN or ERROR; using DEBUG", raw)
}

// storedMessageLogLine is the line logged when a history message is stored.
func storedMessageLogLine(withContent bool, ts time.Time, msgID, sender, chatJID, mediaType, filename, content string) string {
	stamp := ts.Format("2006-01-02 15:04:05")
	if !withContent {
		return fmt.Sprintf("Stored message: [%s] id=%s chat=%s", stamp, msgID, redactID(false, chatJID))
	}
	if mediaType != "" {
		return fmt.Sprintf("Stored message: [%s] %s -> %s: [%s: %s] %s", stamp, sender, chatJID, mediaType, filename, content)
	}
	return fmt.Sprintf("Stored message: [%s] %s -> %s: %s", stamp, sender, chatJID, content)
}

// receivedMessageLogLine is the line printed for a live message. "" means
// print nothing (a text message with no text, as before).
func receivedMessageLogLine(withContent bool, stamp, direction, msgID, sender, chatJID, mediaType, filename, content string) string {
	if mediaType == "" && content == "" {
		return ""
	}
	if !withContent {
		return fmt.Sprintf("[%s] %s id=%s chat=%s", stamp, direction, msgID, redactID(false, chatJID))
	}
	if mediaType != "" {
		return fmt.Sprintf("[%s] %s %s: [%s: %s] %s", stamp, direction, sender, mediaType, filename, content)
	}
	return fmt.Sprintf("[%s] %s %s: %s", stamp, direction, sender, content)
}

// historyContentLogLine is the per-message debug line of a history sync. ""
// means skip it: without content it says nothing the stored line does not.
func historyContentLogLine(withContent bool, content, mediaType string) string {
	if !withContent {
		return ""
	}
	return fmt.Sprintf("Message content: %v, Media Type: %v", content, mediaType)
}

// nameLogLine is a line that carries a contact or group name. On a business
// account that is a third party's personal data, so "" (skip it)
// without content; with content the line is formatted as before.
func nameLogLine(withContent bool, format string, args ...any) string {
	if !withContent {
		return ""
	}
	return fmt.Sprintf(format, args...)
}

// idTagKey is drawn once per process. A tag cannot be turned back into the
// number by hashing every phone number: the key is never written anywhere.
var idTagKey = func() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic("log_privacy: no random source for idTagKey: " + err.Error())
	}
	return k
}()

// redactID is how a JID or a phone number goes into the log. With content it
// is unchanged. Without it a phone number - a user JID, a bare number, an old
// group id "<creator number>-<time>@g.us" - becomes "pn#<tag>" with its server
// kept, the same tag for the same number within the run. A LID ("@lid",
// "@hosted.lid") is a stable id of one person too: it becomes "lid#<tag>" with
// no server, so no "@lid" reaches the log. An id that is not a person (a
// group, a broadcast list, a newsletter) stays as it is.
func redactID(withContent bool, id string) string {
	if withContent || id == "" {
		return id
	}
	user, server := id, ""
	if at := strings.LastIndex(id, "@"); at >= 0 {
		user, server = id[:at], id[at+1:]
	}
	switch server {
	case types.HiddenUserServer, types.HostedLIDServer:
		return idTag("lid#", user)
	case types.BroadcastServer, types.NewsletterServer:
		return id
	case types.GroupServer:
		if !strings.Contains(user, "-") {
			return id
		}
	}
	if !strings.ContainsAny(id, "0123456789") {
		return id
	}
	if user == "" { // "@<number>": the digits are all on the right
		user, server = server, ""
	}
	tag := idTag("pn#", strings.TrimPrefix(user, "+"))
	if server == "" {
		return tag
	}
	return tag + "@" + server
}

// idTag is kind followed by a keyed hash of user without its agent and device
// parts ("<n>.0:3"). The kind is in the hash too, so a LID and a phone number
// with the same digits never share a tag.
func idTag(kind, user string) string {
	if cut := strings.IndexAny(user, ".:"); cut >= 0 {
		user = user[:cut]
	}
	mac := hmac.New(sha256.New, idTagKey)
	mac.Write([]byte(kind + user))
	return kind + hex.EncodeToString(mac.Sum(nil))[:10]
}

// logID is redactID with the bridge's WHATSAPP_LOG_CONTENT, for a log call.
func logID(id any) string {
	return redactID(logMessageContent, fmt.Sprint(id))
}

// personIDInText finds the ids whatsmeow and the bridge write for a person
// inside a longer text: any "<digits>@<server>" JID (redactID keeps a group,
// a broadcast list and a newsletter, and tags the rest), and a Signal address,
// which has no "@": "<pn>", "<lid>_1", "<pn>_128", "<lid>_129", each maybe with
// ":<device>". A bare run of fewer than 10 digits is a time, a count or a size.
var personIDInText = regexp.MustCompile(`\+?\d[\d.:_-]*@[a-z](?:[a-z.]*[a-z])?|\b\d{10,}(?:_\d+)?(?::\d+)?\b`)

// lidAgents are the Signal address agents of a LID: LIDDomain and
// HostedLIDDomain in whatsmeow's types.
var lidAgents = map[string]bool{"1": true, "129": true}

// redactText is redactID for every person id inside a text that was built
// before it is logged: a status, an error, a media path under store/<chat
// JID>/, a whatsmeow line. With content it is unchanged.
func redactText(withContent bool, s string) string {
	if withContent {
		return s
	}
	return personIDInText.ReplaceAllStringFunc(s, func(id string) string {
		if strings.Contains(id, "@") {
			return redactID(false, id)
		}
		user, _, _ := strings.Cut(id, ":")
		user, agent, _ := strings.Cut(user, "_")
		if lidAgents[agent] {
			return idTag("lid#", user)
		}
		return idTag("pn#", user)
	})
}

// logText is redactText with the bridge's WHATSAPP_LOG_CONTENT, for a log call.
func logText(s any) string {
	return redactText(logMessageContent, fmt.Sprint(s))
}

// privateLogger is the logger the bridge and whatsmeow write through. With
// content it is l itself. Without it every line goes through redactText, and
// DEBUG lines are dropped: whatsmeow logs push names and whole stanzas there.
func privateLogger(l waLog.Logger, withContent bool) waLog.Logger {
	if withContent {
		return l
	}
	return redactingLogger{l}
}

type redactingLogger struct{ next waLog.Logger }

func (r redactingLogger) Errorf(msg string, args ...any) {
	r.next.Errorf("%s", redactText(false, fmt.Sprintf(msg, args...)))
}

func (r redactingLogger) Warnf(msg string, args ...any) {
	r.next.Warnf("%s", redactText(false, fmt.Sprintf(msg, args...)))
}

func (r redactingLogger) Infof(msg string, args ...any) {
	r.next.Infof("%s", redactText(false, fmt.Sprintf(msg, args...)))
}

func (r redactingLogger) Debugf(string, ...any) {}

func (r redactingLogger) Sub(module string) waLog.Logger {
	return redactingLogger{r.next.Sub(module)}
}

// sendStatusLogLine is the line logged when /api/send answers. Without
// content a success says "sent": its text names the recipient as the caller
// wrote it, often a bare number.
func sendStatusLogLine(withContent, success bool, status string) string {
	if !withContent {
		if success {
			status = "sent"
		} else {
			status = redactText(false, status)
		}
	}
	return fmt.Sprintf("← /api/send success=%v status=%q", success, status)
}

// uploadLogLine is the line logged when media is uploaded for a send. The
// response holds the media key, which decrypts the file, the URL and direct
// path with their tokens, and the file hashes: without content the line says
// only that the upload happened. With content it is the line as before.
func uploadLogLine(withContent bool, resp whatsmeow.UploadResponse) string {
	if !withContent {
		return "Media uploaded"
	}
	return strings.TrimSuffix(fmt.Sprintln("Media uploaded", resp), "\n")
}
