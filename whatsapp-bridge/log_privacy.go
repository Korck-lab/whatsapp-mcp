package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Message text in the log is the account's correspondents' text in the
// journal. Two env flags control it; both default to the old behavior.
//
//   WHATSAPP_LOG_CONTENT=0  log a message by its id, chat and time only.
//                           Unset or 1: the text is logged as before.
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
		return fmt.Sprintf("Stored message: [%s] id=%s chat=%s", stamp, msgID, chatJID)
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
		return fmt.Sprintf("[%s] %s id=%s chat=%s", stamp, direction, msgID, chatJID)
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
