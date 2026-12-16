package main

import (
	"strings"

	waProto "go.mau.fi/whatsmeow/binary/proto"
)

// vcardPhone is one TEL line of a vCard. WAID is the WhatsApp user number
// WhatsApp puts in the `waid` parameter (item1.TEL;waid=5511...:+55 11 ...);
// it is empty when the card carries none.
type vcardPhone struct {
	Number string
	WAID   string
}

// parseVCard reads the FN and every TEL line of a vCard. Folded lines
// (RFC 6350 §3.2) are unfolded, CRLF and LF are both accepted, and property
// names are matched case-insensitively with any `group.` prefix dropped.
func parseVCard(raw string) (name string, phones []vcardPhone) {
	unfolded := strings.ReplaceAll(raw, "\r\n", "\n")
	unfolded = strings.ReplaceAll(unfolded, "\n ", "")
	unfolded = strings.ReplaceAll(unfolded, "\n\t", "")

	for _, line := range strings.Split(unfolded, "\n") {
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		params := strings.Split(line[:colon], ";")
		value := strings.TrimSpace(line[colon+1:])
		prop := params[0]
		if dot := strings.LastIndexByte(prop, '.'); dot >= 0 {
			prop = prop[dot+1:]
		}
		switch strings.ToUpper(prop) {
		case "FN":
			if name == "" {
				name = vcardEscapes.Replace(value)
			}
		case "TEL":
			p := vcardPhone{Number: value}
			for _, param := range params[1:] {
				if k, v, ok := strings.Cut(param, "="); ok && strings.EqualFold(k, "waid") {
					p.WAID = strings.Trim(v, `"`)
				}
			}
			if p.Number != "" || p.WAID != "" {
				phones = append(phones, p)
			}
		}
	}
	return name, phones
}

// vcardEscapes undoes the RFC 6350 §3.4 text escapes in a property value.
var vcardEscapes = strings.NewReplacer(`\,`, ",", `\;`, ";", `\n`, "\n", `\N`, "\n", `\\`, `\`)

// contactCardContent is the stored content of one shared contact card: the
// display name (the vCard FN when the message carries none), one line per
// TEL number with its waid when present, then a blank line and the raw vCard.
func contactCardContent(c *waProto.ContactMessage) string {
	raw := c.GetVcard()
	fn, phones := parseVCard(raw)
	name := c.GetDisplayName()
	if name == "" {
		name = fn
	}
	var lines []string
	if name != "" {
		lines = append(lines, name)
	}
	for _, p := range phones {
		line := p.Number
		if line == "" {
			line = p.WAID
		}
		if p.WAID != "" {
			line += " (waid " + p.WAID + ")"
		}
		lines = append(lines, line)
	}
	out := strings.Join(lines, "\n")
	if raw != "" {
		out += "\n\n" + raw
	}
	return out
}

// contactsArrayContent is the stored content of a multi-contact share: the
// array's display name when present, then one contactCardContent block per
// contact, each separated by a blank line.
func contactsArrayContent(a *waProto.ContactsArrayMessage) string {
	var blocks []string
	if n := a.GetDisplayName(); n != "" {
		blocks = append(blocks, n)
	}
	for _, c := range a.GetContacts() {
		blocks = append(blocks, contactCardContent(c))
	}
	return strings.Join(blocks, "\n\n")
}
