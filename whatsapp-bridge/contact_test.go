package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	waProto "go.mau.fi/whatsmeow/binary/proto"
	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// Real WhatsApp vCard shape: CRLF line ends, item-grouped TEL with a waid
// parameter, and a folded (RFC 6350 §3.2) FN line.
const vcardWhatsAppCRLF = "BEGIN:VCARD\r\n" +
	"VERSION:3.0\r\n" +
	"N:Silva;Maria;;;\r\n" +
	"FN:Maria da Silva\r\n" +
	" Souza\r\n" +
	"item1.TEL;waid=5511912345678:+55 11 91234-5678\r\n" +
	"item1.X-ABLabel:Celular\r\n" +
	"TEL;type=WORK:+55 11 3333-4444\r\n" +
	"END:VCARD"

func TestParseVCard_WhatsAppCardWithFoldedNameAndWaid(t *testing.T) {
	name, phones := parseVCard(vcardWhatsAppCRLF)

	if name != "Maria da SilvaSouza" {
		t.Errorf("name = %q, want %q", name, "Maria da SilvaSouza")
	}
	want := []vcardPhone{
		{Number: "+55 11 91234-5678", WAID: "5511912345678"},
		{Number: "+55 11 3333-4444"},
	}
	if !reflect.DeepEqual(phones, want) {
		t.Errorf("phones = %#v, want %#v", phones, want)
	}
}

func TestParseVCard_LFOnlyAndLowercaseKeys(t *testing.T) {
	raw := "BEGIN:VCARD\nVERSION:3.0\nfn:João\nitem2.tel;type=CELL;waid=351912000111:+351 912 000 111\nEND:VCARD\n"
	name, phones := parseVCard(raw)
	if name != "João" {
		t.Errorf("name = %q, want %q", name, "João")
	}
	want := []vcardPhone{{Number: "+351 912 000 111", WAID: "351912000111"}}
	if !reflect.DeepEqual(phones, want) {
		t.Errorf("phones = %#v, want %#v", phones, want)
	}
}

func TestParseVCard_EmptyInput(t *testing.T) {
	name, phones := parseVCard("")
	if name != "" || len(phones) != 0 {
		t.Errorf("empty vCard: name=%q phones=%#v, want empty", name, phones)
	}
}

// The exact content a shared contact card stores: the display name, one line
// per TEL (with the waid when present), a blank line, then the raw vCard.
func TestExtractTextContent_ContactMessage(t *testing.T) {
	msg := &waProto.Message{ContactMessage: &waProto.ContactMessage{
		DisplayName: proto.String("Maria Silva"),
		Vcard:       proto.String(vcardWhatsAppCRLF),
	}}

	want := "Maria Silva\n" +
		"+55 11 91234-5678 (waid 5511912345678)\n" +
		"+55 11 3333-4444\n" +
		"\n" + vcardWhatsAppCRLF
	if got := extractTextContent(msg); got != want {
		t.Errorf("extractTextContent(ContactMessage) =\n%q\nwant\n%q", got, want)
	}
}

func TestExtractMediaInfo_ContactMessageIsContactWithNoDownload(t *testing.T) {
	msg := &waProto.Message{ContactMessage: &waProto.ContactMessage{
		DisplayName: proto.String("Maria Silva"),
		Vcard:       proto.String(vcardWhatsAppCRLF),
	}}
	gotType, gotFile, gotURL, gotKey, _, _, gotLen := extractMediaInfo(msg, time.Unix(1710000000, 0), "C1")
	if gotType != "contact" {
		t.Errorf("mediaType = %q, want %q", gotType, "contact")
	}
	if gotFile != "" || gotURL != "" || gotKey != nil || gotLen != 0 {
		t.Errorf("contact must carry no download fields: file=%q url=%q keyLen=%d len=%d",
			gotFile, gotURL, len(gotKey), gotLen)
	}
}

const vcardPedroLF = "BEGIN:VCARD\nVERSION:3.0\nFN:Pedro Lima\nitem1.TEL;waid=5521987654321:+55 21 98765-4321\nEND:VCARD"

// wantPedroCard is the content stored for a card with DisplayName "Pedro Lima"
// and the vcardPedroLF vCard.
const wantPedroCard = "Pedro Lima\n+55 21 98765-4321 (waid 5521987654321)\n\n" + vcardPedroLF

// A multi-contact share stores the array's display name, then one block per
// contact (same shape as a single card), blocks separated by a blank line.
func TestExtractTextContent_ContactsArrayMessage(t *testing.T) {
	msg := &waProto.Message{ContactsArrayMessage: &waProto.ContactsArrayMessage{
		DisplayName: proto.String("2 contacts"),
		Contacts: []*waProto.ContactMessage{
			{DisplayName: proto.String("Maria Silva"), Vcard: proto.String(vcardWhatsAppCRLF)},
			{DisplayName: proto.String("Pedro Lima"), Vcard: proto.String(vcardPedroLF)},
		},
	}}

	want := "2 contacts\n\n" +
		"Maria Silva\n+55 11 91234-5678 (waid 5511912345678)\n+55 11 3333-4444\n\n" + vcardWhatsAppCRLF +
		"\n\n" + wantPedroCard
	if got := extractTextContent(msg); got != want {
		t.Errorf("extractTextContent(ContactsArrayMessage) =\n%q\nwant\n%q", got, want)
	}
}

func TestExtractMediaInfo_ContactsArrayMessageIsContact(t *testing.T) {
	msg := &waProto.Message{ContactsArrayMessage: &waProto.ContactsArrayMessage{
		Contacts: []*waProto.ContactMessage{{DisplayName: proto.String("Pedro Lima")}},
	}}
	gotType, gotFile, gotURL, _, _, _, _ := extractMediaInfo(msg, time.Unix(1710000000, 0), "C2")
	if gotType != "contact" || gotFile != "" || gotURL != "" {
		t.Errorf("got type=%q file=%q url=%q, want contact with no file/url", gotType, gotFile, gotURL)
	}
}

// storedContact reads back the row a gate wrote, so a gate test fails when
// the row is missing (the silent drop of a contact card) or carries the wrong shape.
func storedContact(t *testing.T, ms *MessageStore, chatJID, id string) (content, mediaType string) {
	t.Helper()
	err := ms.db.QueryRow(
		"SELECT content, media_type FROM messages WHERE chat_jid = ? AND id = ?", chatJID, id,
	).Scan(&content, &mediaType)
	if err != nil {
		t.Fatalf("no stored row for %s in %s: %v", id, chatJID, err)
	}
	return content, mediaType
}

func liveContactEvent(id string, m *waProto.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: phonePN, Sender: phonePN},
			ID:            id,
			Timestamp:     time.Now(),
		},
		Message: m,
	}
}

// Live gate: a contact card shared in a chat is stored, not dropped.
func TestHandleMessage_StoresContactCard(t *testing.T) {
	t.Setenv("WEBHOOK_ENABLED", "false")
	ms := newTestMessageStore(t)
	msg := liveContactEvent("live-contact-001", &waProto.Message{ContactMessage: &waProto.ContactMessage{
		DisplayName: proto.String("Pedro Lima"), Vcard: proto.String(vcardPedroLF),
	}})

	handleMessage(newTestClient(&mockLIDStore{}), ms, msg, testLogger())

	content, mediaType := storedContact(t, ms, phonePN.String(), "live-contact-001")
	if mediaType != "contact" {
		t.Errorf("media_type = %q, want contact", mediaType)
	}
	if want := wantPedroCard; content != want {
		t.Errorf("content = %q, want %q", content, want)
	}
}

// Live gate, degenerate cards: no vCard stores the name alone, and a card
// with neither name nor vCard still stores a row. Never a silent drop.
func TestHandleMessage_StoresContactCardWithoutVCard(t *testing.T) {
	t.Setenv("WEBHOOK_ENABLED", "false")
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})

	handleMessage(client, ms, liveContactEvent("live-contact-name-only", &waProto.Message{
		ContactMessage: &waProto.ContactMessage{DisplayName: proto.String("Ana")},
	}), testLogger())
	handleMessage(client, ms, liveContactEvent("live-contact-empty", &waProto.Message{
		ContactMessage: &waProto.ContactMessage{Vcard: proto.String("")},
	}), testLogger())

	if content, mediaType := storedContact(t, ms, phonePN.String(), "live-contact-name-only"); content != "Ana" || mediaType != "contact" {
		t.Errorf("name-only card: content=%q media_type=%q, want %q contact", content, mediaType, "Ana")
	}
	if _, mediaType := storedContact(t, ms, phonePN.String(), "live-contact-empty"); mediaType != "contact" {
		t.Errorf("empty card: media_type=%q, want contact", mediaType)
	}
}

// History gate: a card that arrives through history sync stores the same
// content as the live path, because both read extractTextContent.
func TestHandleHistorySync_StoresContactCardAndArray(t *testing.T) {
	ms := newTestMessageStore(t)
	chatJID := phonePN.String()
	histMsg := func(id string, m *waProto.Message) *waProto.HistorySyncMsg {
		return &waProto.HistorySyncMsg{Message: &waProto.WebMessageInfo{
			Key:              &waCommon.MessageKey{ID: proto.String(id), FromMe: proto.Bool(false)},
			MessageTimestamp: proto.Uint64(uint64(time.Now().Unix())),
			Message:          m,
		}}
	}
	hs := &events.HistorySync{Data: &waProto.HistorySync{
		SyncType: waProto.HistorySync_RECENT.Enum(),
		Conversations: []*waProto.Conversation{{
			ID: proto.String(chatJID),
			Messages: []*waProto.HistorySyncMsg{
				histMsg("hist-contact-001", &waProto.Message{ContactMessage: &waProto.ContactMessage{
					DisplayName: proto.String("Pedro Lima"), Vcard: proto.String(vcardPedroLF),
				}}),
				histMsg("hist-contacts-002", &waProto.Message{ContactsArrayMessage: &waProto.ContactsArrayMessage{
					DisplayName: proto.String("1 contact"),
					Contacts:    []*waProto.ContactMessage{{DisplayName: proto.String("Ana")}},
				}}),
			},
		}},
	}}

	handleHistorySync(newTestClientWithSelf(&mockLIDStore{}, selfPhone), ms, hs, testLogger())

	content, mediaType := storedContact(t, ms, chatJID, "hist-contact-001")
	if want := wantPedroCard; content != want || mediaType != "contact" {
		t.Errorf("history card: content=%q media_type=%q, want %q contact", content, mediaType, want)
	}
	content, mediaType = storedContact(t, ms, chatJID, "hist-contacts-002")
	if content != "1 contact\n\nAna" || mediaType != "contact" {
		t.Errorf("history array: content=%q media_type=%q, want %q contact", content, mediaType, "1 contact\n\nAna")
	}
}

// /api/download on a contact row refuses with a clear error before it touches
// the disk: a card has no media, its content column is the whole card.
func TestDownloadMedia_RefusesContactRow(t *testing.T) {
	t.Chdir(t.TempDir())
	ms := newTestMessageStore(t)
	chatJID := phonePN.String()
	if err := ms.StoreMessage("contact-dl-001", chatJID, phonePN.User, "Ana", time.Now(), false,
		"contact", "", "", nil, nil, nil, 0, ""); err != nil {
		t.Fatalf("seed contact row: %v", err)
	}

	ok, _, _, _, err := downloadMedia(nil, ms, "contact-dl-001", chatJID)

	if ok || err == nil {
		t.Fatalf("downloadMedia on a contact row: ok=%v err=%v, want refusal", ok, err)
	}
	if want := "contact card has no media to download"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to contain %q", err, want)
	}
	if _, statErr := os.Stat("store"); !os.IsNotExist(statErr) {
		t.Errorf("downloadMedia created store/ for a contact row (stat err %v)", statErr)
	}
}

// A TEL line folded inside its waid parameter (tab continuation), a quoted
// waid, and an escaped FN: the parser must keep the number, the bare waid
// and the unescaped name.
func TestParseVCard_FoldedTelQuotedWaidEscapedName(t *testing.T) {
	raw := "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Silva\\, Maria\r\n" +
		"item1.TEL;wa\r\n\tid=5511912345678:+55 11 91234-5678\r\n" +
		"item2.TEL;waid=\"5511900001111\":+55 11 90000-1111\r\nEND:VCARD\r\n"
	name, phones := parseVCard(raw)
	if name != "Silva, Maria" {
		t.Errorf("name = %q, want %q", name, "Silva, Maria")
	}
	want := []vcardPhone{
		{Number: "+55 11 91234-5678", WAID: "5511912345678"},
		{Number: "+55 11 90000-1111", WAID: "5511900001111"},
	}
	if !reflect.DeepEqual(phones, want) {
		t.Errorf("phones = %#v, want %#v", phones, want)
	}
}

// No display name and no FN: the content starts at the first number, not
// with an empty line; a TEL with a waid and no value prints the waid alone.
func TestExtractTextContent_ContactWithoutNameOrNumberValue(t *testing.T) {
	raw := "BEGIN:VCARD\nVERSION:3.0\nTEL;waid=5511912345678:\nEND:VCARD"
	msg := &waProto.Message{ContactMessage: &waProto.ContactMessage{Vcard: proto.String(raw)}}
	want := "5511912345678 (waid 5511912345678)\n\n" + raw
	if got := extractTextContent(msg); got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
}

// History gate now reads extractTextContent for every kind, so a captioned
// image re-synced from history keeps its caption instead of storing "".
func TestHandleHistorySync_StoresImageCaption(t *testing.T) {
	ms := newTestMessageStore(t)
	chatJID := phonePN.String()
	hs := &events.HistorySync{Data: &waProto.HistorySync{
		SyncType: waProto.HistorySync_RECENT.Enum(),
		Conversations: []*waProto.Conversation{{
			ID: proto.String(chatJID),
			Messages: []*waProto.HistorySyncMsg{{Message: &waProto.WebMessageInfo{
				Key:              &waCommon.MessageKey{ID: proto.String("hist-img-001"), FromMe: proto.Bool(false)},
				MessageTimestamp: proto.Uint64(uint64(time.Now().Unix())),
				Message:          &waProto.Message{ImageMessage: &waProto.ImageMessage{Caption: proto.String("look at this")}},
			}}},
		}},
	}}

	handleHistorySync(newTestClientWithSelf(&mockLIDStore{}, selfPhone), ms, hs, testLogger())

	if content, mediaType := storedContact(t, ms, chatJID, "hist-img-001"); content != "look at this" || mediaType != "image" {
		t.Errorf("history image: content=%q media_type=%q, want %q image", content, mediaType, "look at this")
	}
}
