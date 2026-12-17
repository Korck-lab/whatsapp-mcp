package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"
)

// Message text, a contact or group name and a phone number in the log are
// the account's correspondents' personal data in the journal. Two env flags
// control it; both default to the old behavior.
//
//   WHATSAPP_LOG_CONTENT=0  log a message by its id, chat and time only; skip
//                           a line that names a contact or group; log a phone
//                           number only as a per-run tag (redactID).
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

// nameLogLine is a line that carries a contact or group name. On the
// Corporate WhatsApp that is a third party's personal data, so "" (skip it)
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
// kept, the same tag for the same number within the run. An id that is not a
// number (a group, a LID, a broadcast list) stays as it is.
func redactID(withContent bool, id string) string {
	if withContent || id == "" {
		return id
	}
	user, server := id, ""
	if at := strings.LastIndex(id, "@"); at >= 0 {
		user, server = id[:at], id[at+1:]
	}
	switch server {
	case "lid", "hosted.lid", "broadcast", "newsletter":
		return id
	case "g.us":
		if !strings.Contains(user, "-") {
			return id
		}
	}
	if !strings.ContainsAny(user, "0123456789") {
		return id
	}
	if colon := strings.Index(user, ":"); colon >= 0 {
		user = user[:colon]
	}
	mac := hmac.New(sha256.New, idTagKey)
	mac.Write([]byte(strings.TrimPrefix(user, "+")))
	tag := "pn#" + hex.EncodeToString(mac.Sum(nil))[:10]
	if server == "" {
		return tag
	}
	return tag + "@" + server
}

// logID is redactID with the bridge's WHATSAPP_LOG_CONTENT, for a log call.
func logID(id any) string {
	return redactID(logMessageContent, fmt.Sprint(id))
}
