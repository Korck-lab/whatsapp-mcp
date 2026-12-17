package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// Every number here is invented. Area code 00 does not exist in Brazil, and
// 555-01xx is the fictional US range.
var (
	cfCustomer     = types.JID{User: "5500987650001", Server: types.DefaultUserServer}
	cfStranger     = types.JID{User: "5500987650002", Server: types.DefaultUserServer}
	cfGroup        = types.JID{User: "120000000000000001", Server: types.GroupServer}
	cfCustomerLID  = types.JID{User: "900000000000001", Server: types.HiddenUserServer}
	cfUnknownLID   = types.JID{User: "900000000000002", Server: types.HiddenUserServer}
	cfOldFormPhone = types.JID{User: "550087650003", Server: types.DefaultUserServer} // no 9th digit
)

// newCorporateStore writes a corporate messages.db with one direct chat per
// given JID, as the corporate bridge would, and returns its path.
func newCorporateStore(t *testing.T, chats ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "messages.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corporate fixture: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, last_message_time TIMESTAMP)`); err != nil {
		t.Fatalf("create corporate fixture: %v", err)
	}
	for _, c := range chats {
		if _, err := db.Exec(`INSERT INTO chats (jid) VALUES (?)`, c); err != nil {
			t.Fatalf("insert corporate fixture: %v", err)
		}
	}
	return path
}

// withCustomerFilter turns the filter on for one test, as the env would for
// the personal instance.
func withCustomerFilter(t *testing.T, corporateDB string) *customerFilter {
	t.Helper()
	return withCustomerFilterState(t, corporateDB, t.TempDir())
}

// withCustomerFilterState is withCustomerFilter with a given state directory,
// so a test can start the filter twice over one state, as a restart does.
func withCustomerFilterState(t *testing.T, corporateDB, dir string) *customerFilter {
	t.Helper()
	f, err := newCustomerFilter(corporateDB, filepath.Join(dir, "ignore.txt"), filepath.Join(dir, "allow.txt"), dir)
	if err != nil {
		t.Fatalf("newCustomerFilter: %v", err)
	}
	prev := activeCustomerFilter
	activeCustomerFilter = f
	t.Cleanup(func() { activeCustomerFilter = prev })
	return f
}

func textEvent(chat, sender types.JID, id string) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender},
			ID:            id,
			Timestamp:     time.Unix(1710000000, 0),
		},
		Message: &waProto.Message{Conversation: proto.String("invented text")},
	}
}

func countRows(t *testing.T, ms *MessageStore) (chats, messages int) {
	t.Helper()
	if err := ms.db.QueryRow(`SELECT COUNT(*) FROM chats`).Scan(&chats); err != nil {
		t.Fatalf("count chats: %v", err)
	}
	if err := ms.db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&messages); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	return
}

// The rule the ticket names first: a direct chat whose number has no chat in
// the corporate store never reaches the store. Not the chat, not the message.
func TestCustomerFilter_DirectChatWithNoCorporateCounterpartNeverReachesStore(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)

	handleMessage(newTestClient(&mockLIDStore{}), ms, textEvent(cfStranger, cfStranger, "cf-stranger-1"), testLogger())

	if chats, msgs := countRows(t, ms); chats != 0 || msgs != 0 {
		t.Fatalf("stranger reached the store: chats=%d messages=%d, want 0 and 0", chats, msgs)
	}
}

// The control: a direct chat whose number also talks to the corporate number
// is kept, so the filter is not a filter that drops everything.
func TestCustomerFilter_DirectChatWithCorporateCounterpartIsKept(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)

	handleMessage(newTestClient(&mockLIDStore{}), ms, textEvent(cfCustomer, cfCustomer, "cf-customer-1"), testLogger())

	if chats, msgs := countRows(t, ms); chats != 1 || msgs != 1 {
		t.Fatalf("customer chat: chats=%d messages=%d, want 1 and 1", chats, msgs)
	}
}

// The second rule the ticket names: a group never reaches the store, not
// even when its sender is a customer of the corporate number.
func TestCustomerFilter_GroupNeverReachesStore(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String(), cfGroup.String()))
	ms := newTestMessageStore(t)

	handleMessage(newTestClient(&mockLIDStore{}), ms, textEvent(cfGroup, cfCustomer, "cf-group-1"), testLogger())

	if chats, msgs := countRows(t, ms); chats != 0 || msgs != 0 {
		t.Fatalf("group reached the store: chats=%d messages=%d, want 0 and 0", chats, msgs)
	}
}

func historyConversation(chat types.JID, id string) *waProto.Conversation {
	return &waProto.Conversation{
		ID: proto.String(chat.String()),
		Messages: []*waProto.HistorySyncMsg{{
			Message: &waProto.WebMessageInfo{
				Key:              &waCommon.MessageKey{ID: proto.String(id), FromMe: proto.Bool(false), RemoteJID: proto.String(chat.String())},
				MessageTimestamp: proto.Uint64(1710000000),
				Message:          &waProto.Message{Conversation: proto.String("invented history text")},
			},
		}},
	}
}

func storedChats(t *testing.T, ms *MessageStore) map[string]bool {
	t.Helper()
	rows, err := ms.db.Query(`SELECT jid FROM chats UNION SELECT chat_jid FROM messages`)
	if err != nil {
		t.Fatalf("read stored chats: %v", err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]bool{}
	for rows.Next() {
		var j string
		_ = rows.Scan(&j)
		got[j] = true
	}
	return got
}

// History sync is intake too: the same rule holds for every conversation of
// a sync, before anything is written.
func TestCustomerFilter_HistorySyncKeepsOnlyCustomerDirectChats(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String(), cfGroup.String()))
	ms := newTestMessageStore(t)
	sync := &events.HistorySync{Data: &waProto.HistorySync{
		SyncType: waProto.HistorySync_INITIAL_BOOTSTRAP.Enum(),
		Conversations: []*waProto.Conversation{
			historyConversation(cfStranger, "cf-h-stranger"),
			historyConversation(cfGroup, "cf-h-group"),
			historyConversation(cfCustomer, "cf-h-customer"),
		},
	}}

	handleHistorySync(newTestClient(&mockLIDStore{}), ms, sync, testLogger())

	got := storedChats(t, ms)
	if len(got) != 1 || !got[cfCustomer.String()] {
		t.Fatalf("history sync stored %d chats, want only the customer's (customer kept: %v)", len(got), got[cfCustomer.String()])
	}
}

// A lid chat is compared by its number: it resolves first (message alt, then
// the LID store), or it is dropped.
func TestCustomerFilter_LIDChatResolvesToItsNumberOrIsDropped(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{pnByLID: map[types.JID]types.JID{cfCustomerLID: cfCustomer}})

	handleMessage(client, ms, textEvent(cfCustomerLID, cfCustomerLID, "cf-lid-customer"), testLogger())
	handleMessage(client, ms, textEvent(cfUnknownLID, cfUnknownLID, "cf-lid-unknown"), testLogger())
	handleHistorySync(client, ms, &events.HistorySync{Data: &waProto.HistorySync{
		SyncType:      waProto.HistorySync_RECENT.Enum(),
		Conversations: []*waProto.Conversation{historyConversation(cfUnknownLID, "cf-h-lid-unknown")},
	}}, testLogger())

	got := storedChats(t, ms)
	if len(got) != 1 || !got[cfCustomer.String()] {
		t.Fatalf("stored %d chats, want only the customer's under its number (kept: %v)", len(got), got[cfCustomer.String()])
	}
}

// A live lid message carries its number in SenderAlt; that is enough.
func TestCustomerFilter_LIDMessageResolvesByItsAlt(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	evt := textEvent(cfCustomerLID, cfCustomerLID, "cf-lid-alt")
	evt.Info.SenderAlt = cfCustomer

	handleMessage(newTestClient(&mockLIDStore{}), ms, evt, testLogger())

	if got := storedChats(t, ms); len(got) != 1 || !got[cfCustomer.String()] {
		t.Fatalf("stored %d chats, want the customer's", len(got))
	}
}

// One normal form: a Brazilian mobile number with and without its 9th digit
// is one number, in either store. A landline (local part 2-5) is not changed.
func TestCustomerFilter_NumbersCompareInOneNormalForm(t *testing.T) {
	cases := []struct {
		name      string
		corporate string
		personal  types.JID
		kept      bool
	}{
		{"old form in corporate, new form here", cfOldFormPhone.String(), types.JID{User: "5500987650003", Server: types.DefaultUserServer}, true},
		{"new form in corporate, old form here", "5500987650003@s.whatsapp.net", cfOldFormPhone, true},
		{"device suffix here", cfCustomer.String(), types.JID{User: cfCustomer.User, Device: 7, Server: types.DefaultUserServer}, true},
		{"landline is not given a 9", "550032650004@s.whatsapp.net", types.JID{User: "5500932650004", Server: types.DefaultUserServer}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withCustomerFilter(t, newCorporateStore(t, c.corporate))
			ms := newTestMessageStore(t)
			handleMessage(newTestClient(&mockLIDStore{}), ms, textEvent(c.personal, c.personal, "cf-nf"), testLogger())
			if kept := len(storedChats(t, ms)) == 1; kept != c.kept {
				t.Fatalf("kept = %v, want %v", kept, c.kept)
			}
		})
	}
}

// Fabrício's "ignorar" mark drops a chat that passes the filter. The mark is
// a number per line in the ignore file; a mark added while the bridge runs is
// honored from the next event on.
func TestCustomerFilter_IgnoredChatIsDroppedEvenWhenItPasses(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String(), cfOldFormPhone.String()))
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})

	// In the old form, to prove the mark is read in the normal form too.
	if err := os.WriteFile(f.ignoreFile, []byte("# ignorar\n"+cfOldFormPhone.User+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handleMessage(client, ms, textEvent(cfCustomer, cfCustomer, "cf-ign-kept"), testLogger())
	newForm := types.JID{User: "5500987650003", Server: types.DefaultUserServer}
	handleMessage(client, ms, textEvent(newForm, newForm, "cf-ign-dropped"), testLogger())

	got := storedChats(t, ms)
	if len(got) != 1 || !got[cfCustomer.String()] {
		t.Fatalf("stored %d chats, want only the unmarked customer's", len(got))
	}
}

func addCorporateChat(t *testing.T, path string, jid types.JID) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`INSERT INTO chats (jid) VALUES (?)`, jid.String()); err != nil {
		t.Fatal(err)
	}
}

// A chat dropped once is not kept later: not when its number later writes to
// the corporate number, and not after a restart.
func TestCustomerFilter_ChatDroppedOnceIsNotKeptLater(t *testing.T) {
	corporate := newCorporateStore(t, cfCustomer.String())
	state := t.TempDir()
	f := withCustomerFilterState(t, corporate, state)
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})

	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-once-1"), testLogger())
	addCorporateChat(t, corporate, cfStranger)
	f.mu.Lock()
	f.loadedAt = time.Time{} // the next event re-reads the corporate store
	f.mu.Unlock()
	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-once-2"), testLogger())

	withCustomerFilterState(t, corporate, state) // a restart over the same state
	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-once-3"), testLogger())

	// The control: a number never dropped, added to the corporate store after
	// the start, is kept after the restart reads it.
	fresh := types.JID{User: "5500987650005", Server: types.DefaultUserServer}
	addCorporateChat(t, corporate, fresh)
	withCustomerFilterState(t, corporate, state)
	handleMessage(client, ms, textEvent(fresh, fresh, "cf-once-fresh"), testLogger())

	got := storedChats(t, ms)
	if got[cfStranger.String()] || !got[fresh.String()] || len(got) != 1 {
		t.Fatalf("dropped chat kept: %v; fresh customer kept: %v; chats: %d", got[cfStranger.String()], got[fresh.String()], len(got))
	}
}

// The dropped list holds no number: only keyed digests, in files of mode
// 0600 that only this instance reads.
func TestCustomerFilter_DroppedListHoldsNoNumber(t *testing.T) {
	state := t.TempDir()
	withCustomerFilterState(t, newCorporateStore(t, cfCustomer.String()), state)
	handleMessage(newTestClient(&mockLIDStore{}), newTestMessageStore(t), textEvent(cfStranger, cfStranger, "cf-digest"), testLogger())

	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no dropped list was written")
	}
	for _, e := range entries {
		p := filepath.Join(state, e.Name())
		st, _ := os.Stat(p)
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %o, want 600", e.Name(), st.Mode().Perm())
		}
		data, _ := os.ReadFile(p)
		if strings.Contains(string(data), cfStranger.User) || strings.Contains(string(data), cfStranger.User[4:]) {
			t.Errorf("%s holds the dropped number in clear", e.Name())
		}
	}
}

// A lid chat dropped because it did not resolve stays dropped when the LID
// store later maps it to a customer's number.
func TestCustomerFilter_LIDDroppedUnresolvedStaysDroppedOnceResolved(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	lids := &mockLIDStore{pnByLID: map[types.JID]types.JID{}}
	client := newTestClient(lids)

	handleMessage(client, ms, textEvent(cfCustomerLID, cfCustomerLID, "cf-lid-1"), testLogger())
	lids.pnByLID[cfCustomerLID] = cfCustomer
	handleMessage(client, ms, textEvent(cfCustomerLID, cfCustomerLID, "cf-lid-2"), testLogger())

	if chats, msgs := countRows(t, ms); chats != 0 || msgs != 0 {
		t.Fatalf("a lid chat dropped once was kept later: chats=%d messages=%d", chats, msgs)
	}
}

// captureOutput runs fn with stdout piped, and with a DEBUG logger that
// writes there too, and returns everything written.
func captureOutput(t *testing.T, fn func(logger waLog.Logger)) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	func() {
		defer func() { os.Stdout = old }()
		fn(waLog.Stdout("Test", "DEBUG", false))
	}()
	_ = w.Close()
	return <-done
}

// A dropped chat is not logged: no line names its number, its lid, its
// message id or its per-run tag, at any level, with the content gate off.
// What the log holds is a count with no identifier (nothing is dropped
// silently).
func TestCustomerFilter_DroppedChatLeavesNoLineThatNamesIt(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})

	out := captureOutput(t, func(logger waLog.Logger) {
		handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cfDropIdStranger"), logger)
		handleMessage(client, ms, textEvent(cfGroup, cfStranger, "cfDropIdGroup"), logger)
		handleMessage(client, ms, textEvent(cfUnknownLID, cfUnknownLID, "cfDropIdLid"), logger)
		handleHistorySync(client, ms, &events.HistorySync{Data: &waProto.HistorySync{
			SyncType:      waProto.HistorySync_RECENT.Enum(),
			Conversations: []*waProto.Conversation{historyConversation(cfStranger, "cfDropIdHist"), historyConversation(cfGroup, "cfDropIdHistGroup")},
		}}, logger)
		f.logDrops(logger, true)
	})

	for _, secret := range []string{cfStranger.User, cfStranger.User[4:], cfGroup.User, cfUnknownLID.User, "cfDropId", redactID(false, cfStranger.String()), redactID(false, cfGroup.String())} {
		if strings.Contains(out, secret) {
			t.Errorf("the output names a dropped chat (%q)", secret)
		}
	}
	if !strings.Contains(out, "customer filter: dropped") || !strings.Contains(out, "(5 since start)") {
		t.Errorf("the output holds no drop count; got:\n%s", out)
	}
}

// Calls are intake too: a call from a stranger or in a group is not stored
// and not logged; a customer's call is stored.
func TestCustomerFilter_CallsFromOutsideTheFilterAreNotStored(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	client := newTestClientWithSelf(&mockLIDStore{}, selfPhone)
	call := func(id string, from, group types.JID) types.BasicCallMeta {
		return types.BasicCallMeta{From: from, CallCreator: from, GroupJID: group, CallID: id, Timestamp: time.Unix(1710000000, 0)}
	}

	out := captureOutput(t, func(logger waLog.Logger) {
		handleCallOffer(client, ms, call("cfCallStranger", cfStranger, types.EmptyJID), "voice", false, logger)
		handleCallOffer(client, ms, call("cfCallGroup", cfCustomer, cfGroup), "voice", true, logger)
		handleCallOffer(client, ms, call("cfCallLid", cfUnknownLID, types.EmptyJID), "voice", false, logger)
		handleCallOffer(client, ms, call("cfCallCustomer", cfCustomer, types.EmptyJID), "voice", false, testLogger())
	})

	var n int
	if err := ms.db.QueryRow(`SELECT COUNT(*) FROM calls`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("calls stored = %d, want 1 (the customer's)", n)
	}
	for _, secret := range []string{"cfCallStranger", "cfCallGroup", "cfCallLid", redactID(false, cfStranger.String())} {
		if strings.Contains(out, secret) {
			t.Errorf("the output names a dropped call (%q)", secret)
		}
	}
}

// A read receipt of a dropped chat writes nothing and names nothing.
func TestCustomerFilter_ReceiptOfDroppedChatIsNotLogged(t *testing.T) {
	withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{pnByLID: map[types.JID]types.JID{cfUnknownLID: cfStranger}})
	receipt := &events.Receipt{
		MessageSource: types.MessageSource{Chat: cfUnknownLID, Sender: cfUnknownLID, IsFromMe: true},
		MessageIDs:    []types.MessageID{"cfRcptId"},
		Timestamp:     time.Unix(1710000000, 0),
		Type:          types.ReceiptTypeReadSelf,
	}

	out := captureOutput(t, func(logger waLog.Logger) { handleReceipt(client, ms, receipt, logger) })

	for _, secret := range []string{cfStranger.User, cfUnknownLID.User, redactID(false, cfStranger.String()), redactID(false, cfUnknownLID.String())} {
		if strings.Contains(out, secret) {
			t.Errorf("the output names a dropped chat (%q):\n%s", secret, out)
		}
	}
}

// recordingContacts is a whatsmeow ContactStore that records each write.
type recordingContacts struct {
	store.NoopStore
	wrote []types.JID
}

func (r *recordingContacts) PutPushName(_ context.Context, u types.JID, _ string) (bool, string, error) {
	r.wrote = append(r.wrote, u)
	return true, "", nil
}
func (r *recordingContacts) PutBusinessName(_ context.Context, u types.JID, _ string) (bool, string, error) {
	r.wrote = append(r.wrote, u)
	return true, "", nil
}
func (r *recordingContacts) PutContactName(_ context.Context, u types.JID, _, _ string) error {
	r.wrote = append(r.wrote, u)
	return nil
}
func (r *recordingContacts) PutAllContactNames(_ context.Context, cs []store.ContactEntry) error {
	for _, c := range cs {
		r.wrote = append(r.wrote, c.JID)
	}
	return nil
}

// whatsmeow writes names of every contact it sees into the device store
// (push names, the address book from app state). With the filter on, a
// name is written only for a customer: a stranger's or a group member's name
// never reaches the device store either.
func TestCustomerFilter_DeviceStoreGetsNamesOfCustomersOnly(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	inner := &recordingContacts{}
	dev := &store.Device{Contacts: inner, LIDs: &mockLIDStore{pnByLID: map[types.JID]types.JID{cfCustomerLID: cfCustomer}}}
	f.wrapDeviceStore(dev)
	ctx := context.Background()

	_, _, _ = dev.Contacts.PutPushName(ctx, cfStranger, "invented")
	_, _, _ = dev.Contacts.PutBusinessName(ctx, cfUnknownLID, "invented")
	_ = dev.Contacts.PutContactName(ctx, cfStranger, "invented", "invented")
	_ = dev.Contacts.PutAllContactNames(ctx, []store.ContactEntry{{JID: cfStranger}, {JID: cfCustomer}, {JID: cfCustomerLID}})
	_, _, _ = dev.Contacts.PutPushName(ctx, cfCustomer, "invented")

	if len(inner.wrote) != 3 {
		t.Fatalf("device store got %d name writes, want 3 (the customer's, by number and by lid)", len(inner.wrote))
	}
	for _, j := range inner.wrote {
		if j != cfCustomer && j != cfCustomerLID {
			t.Fatalf("device store got a name for a chat outside the filter")
		}
	}
}

// A name lookup never marks a chat dropped: a customer whose name arrives
// before the LID store knows the lid is still kept later.
func TestCustomerFilter_NameWriteDoesNotMarkAChatDropped(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	lids := &mockLIDStore{pnByLID: map[types.JID]types.JID{}}
	dev := &store.Device{Contacts: &recordingContacts{}, LIDs: lids}
	f.wrapDeviceStore(dev)
	_, _, _ = dev.Contacts.PutPushName(context.Background(), cfCustomerLID, "invented")

	lids.pnByLID[cfCustomerLID] = cfCustomer
	ms := newTestMessageStore(t)
	handleMessage(&whatsmeow.Client{Store: dev}, ms, textEvent(cfCustomerLID, cfCustomerLID, "cf-name-first"), testLogger())

	if got := storedChats(t, ms); !got[cfCustomer.String()] {
		t.Fatal("a name write before the lid resolved dropped the customer's chat")
	}
}

type recordingSettings struct {
	store.NoopStore
	wrote []types.JID
}

func (r *recordingSettings) PutMutedUntil(_ context.Context, c types.JID, _ time.Time) error {
	r.wrote = append(r.wrote, c)
	return nil
}
func (r *recordingSettings) PutPinned(_ context.Context, c types.JID, _ bool) error {
	r.wrote = append(r.wrote, c)
	return nil
}
func (r *recordingSettings) PutArchived(_ context.Context, c types.JID, _ bool) error {
	r.wrote = append(r.wrote, c)
	return nil
}
func (r *recordingSettings) PutMessageSecrets(_ context.Context, in []store.MessageSecretInsert) error {
	for _, i := range in {
		r.wrote = append(r.wrote, i.Chat)
	}
	return nil
}
func (r *recordingSettings) PutPrivacyTokens(_ context.Context, tokens ...store.PrivacyToken) error {
	for _, tk := range tokens {
		r.wrote = append(r.wrote, tk.User)
	}
	return nil
}
func (r *recordingSettings) PutMessageSecret(_ context.Context, c, _ types.JID, _ types.MessageID, _ []byte) error {
	r.wrote = append(r.wrote, c)
	return nil
}

// Chat settings (mute, pin, archive) and message secrets are keyed by chat
// in the device store; with the filter on they are written for a customer's
// chat only.
func TestCustomerFilter_DeviceStoreChatSettingsAndSecretsOfCustomersOnly(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	rec := &recordingSettings{}
	dev := &store.Device{Contacts: &recordingContacts{}, ChatSettings: rec, MsgSecrets: rec, LIDs: &mockLIDStore{}}
	f.wrapDeviceStore(dev)
	ctx := context.Background()

	for _, c := range []types.JID{cfStranger, cfGroup, cfCustomer} {
		_ = dev.ChatSettings.PutMutedUntil(ctx, c, time.Time{})
		_ = dev.ChatSettings.PutPinned(ctx, c, true)
		_ = dev.ChatSettings.PutArchived(ctx, c, true)
		_ = dev.MsgSecrets.PutMessageSecret(ctx, c, c, "id", []byte{1})
	}
	_ = dev.MsgSecrets.PutMessageSecrets(ctx, []store.MessageSecretInsert{{Chat: cfGroup}, {Chat: cfStranger}, {Chat: cfCustomer}})

	if len(rec.wrote) != 5 {
		t.Fatalf("device store got %d chat writes, want 5 (the customer's)", len(rec.wrote))
	}
	for _, c := range rec.wrote {
		if c != cfCustomer {
			t.Fatal("device store got a chat write outside the filter")
		}
	}
}

// The switch: off unless WHATSAPP_CUSTOMER_FILTER=1, so the corporate
// instance is unchanged; on, it fails closed (no filter, no start) when its
// value is unknown or the corporate store cannot be read.
func TestCustomerFilterFromEnv(t *testing.T) {
	corporate := newCorporateStore(t, cfCustomer.String())
	cases := []struct {
		name, on, db string
		wantOn       bool
		wantErr      bool
	}{
		{"unset is off", "", "", false, false},
		{"0 is off", "0", corporate, false, false},
		{"1 with a corporate store is on", "1", corporate, true, false},
		{"1 with no corporate store fails", "1", "", false, true},
		{"1 with a missing corporate store fails", "1", filepath.Join(t.TempDir(), "none.db"), false, true},
		{"an unknown value fails", "yes please", corporate, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("WHATSAPP_CUSTOMER_FILTER", c.on)
			t.Setenv("WHATSAPP_CUSTOMER_FILTER_CORPORATE_DB", c.db)
			t.Setenv("WHATSAPP_CUSTOMER_FILTER_STATE_DIR", t.TempDir())
			f, err := customerFilterFromEnv()
			if (err != nil) != c.wantErr || (f != nil) != c.wantOn {
				t.Fatalf("on=%v err=%v, want on=%v err=%v", f != nil, err, c.wantOn, c.wantErr)
			}
		})
	}
}

// With WHATSAPP_READ_ONLY=1 every endpoint that makes the account send or
// change something answers 403 before it reads the body; health still
// answers.
func TestReadOnlyRefusesEveryEndpointThatSends(t *testing.T) {
	const token = "readonlytesttoken1234567890abcd"
	t.Setenv("WHATSAPP_READ_ONLY", "1")
	mux := newRESTMux(newTestClient(&mockLIDStore{}), newTestMessageStore(t), 8080, token, nil)
	for _, path := range []string{"/api/send", "/api/react", "/api/typing", "/api/mark-read", "/api/archive", "/api/group/create", "/api/group/participants", "/api/group/photo"} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		if resp.Code != http.StatusForbidden {
			t.Errorf("%s answered %d, want 403", path, resp.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code == http.StatusForbidden {
		t.Errorf("/api/health answered 403 in read-only mode")
	}
}

// Read-only is an allow-list: a path the bridge gains later is refused until
// somebody names it read-only. A new sending endpoint is closed by default.
func TestReadOnlyRefusesAPathItDoesNotKnow(t *testing.T) {
	const token = "readonlytesttoken1234567890abcd"
	t.Setenv("WHATSAPP_READ_ONLY", "1")
	mux := newRESTMux(newTestClient(&mockLIDStore{}), newTestMessageStore(t), 8080, token, nil)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/some-future-send", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden {
		t.Errorf("an unknown path answered %d in read-only mode, want 403", resp.Code)
	}
}

// An unknown WHATSAPP_READ_ONLY value is an error, and the REST mux treats it
// as on: a typo never turns sending back on.
func TestReadOnlyUnknownValueFailsClosed(t *testing.T) {
	for _, c := range []struct {
		val     string
		wantOn  bool
		wantErr bool
	}{{"", false, false}, {"0", false, false}, {"1", true, false}, {"true", true, false}, {"yes-please", true, true}} {
		t.Setenv("WHATSAPP_READ_ONLY", c.val)
		on, err := readOnlyFromEnv()
		if on != c.wantOn || (err != nil) != c.wantErr {
			t.Errorf("%q: on=%v err=%v, want on=%v err=%v", c.val, on, err, c.wantOn, c.wantErr)
		}
	}
	const token = "readonlytesttoken1234567890abcd"
	t.Setenv("WHATSAPP_READ_ONLY", "yes-please")
	mux := newRESTMux(newTestClient(&mockLIDStore{}), newTestMessageStore(t), 8080, token, nil)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/send", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden {
		t.Errorf("/api/send answered %d with an unknown read-only value, want 403", resp.Code)
	}
}

// A dropped chat the filter cannot save, and a corporate store it cannot
// read, each write a line with no identifier: nothing fails silently.
func TestCustomerFilterStateFailureIsReportedWithNoIdentifier(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory mode this test relies on")
	}
	corp := newCorporateStore(t)
	dir := t.TempDir()
	f := withCustomerFilterState(t, corp, dir)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := os.Remove(corp); err != nil {
		t.Fatal(err)
	}
	f.loadedAt = time.Time{}
	out := captureOutput(t, func(logger waLog.Logger) {
		f.admitChat(cfStranger, types.EmptyJID, "")
		f.logDrops(logger, true)
	})
	if !strings.Contains(out, "could not save 1 dropped") {
		t.Errorf("a failed save of the dropped list left no line: %q", out)
	}
	if !strings.Contains(out, "could not read the corporate store") {
		t.Errorf("a failed corporate read left no line: %q", out)
	}
	if strings.Contains(out, cfStranger.User) {
		t.Errorf("the failure line names the chat")
	}
}

// A drop is for good, so it is decided on a fresh read: a number the
// corporate store learned a moment ago is kept, not dropped by a stale set.
func TestNewCorporateCustomerIsNotDroppedByAStaleSet(t *testing.T) {
	corp := newCorporateStore(t)
	f := withCustomerFilter(t, corp)
	addCorporateChat(t, corp, cfCustomer)
	f.mu.Lock()
	f.loadedAt = time.Now().Add(-2 * corporateRecheck)
	f.mu.Unlock()
	if !f.admitChat(cfCustomer, types.EmptyJID, "") {
		t.Fatalf("a customer the corporate store holds now was dropped on a stale set")
	}
}

// whatsmeow stores a privacy token for each contact that sends one. With the
// filter on, only a customer's token is written; the bridge never sends, so
// it never needs a stranger's.
func TestCustomerFilter_DeviceStorePrivacyTokensOfCustomersOnly(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	rec := &recordingSettings{}
	dev := &store.Device{Contacts: &recordingContacts{}, PrivacyTokens: rec, LIDs: &mockLIDStore{}}
	f.wrapDeviceStore(dev)
	_ = dev.PrivacyTokens.PutPrivacyTokens(context.Background(),
		store.PrivacyToken{User: cfStranger}, store.PrivacyToken{User: cfGroup}, store.PrivacyToken{User: cfCustomer})
	if len(rec.wrote) != 1 || rec.wrote[0] != cfCustomer {
		t.Fatalf("device store got %d privacy tokens, want only the customer's", len(rec.wrote))
	}
}

// writeList writes an allow or ignore list, as the project's commands do.
func writeList(t *testing.T, path string, numbers ...string) {
	t.Helper()
	body := "# invented numbers\n"
	for _, n := range numbers {
		body += n + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The owner's addendum: a direct chat whose number Fabrício names is kept,
// though it has no corporate counterpart. A group is still dropped.
func TestCustomerFilter_AllowListedNumberWithNoCorporateCounterpartIsKept(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})
	writeList(t, f.allowFile, cfStranger.User, cfGroup.User)

	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-allow-1"), testLogger())
	handleMessage(client, ms, textEvent(cfGroup, cfStranger, "cf-allow-group"), testLogger())

	got := storedChats(t, ms)
	if len(got) != 1 || !got[cfStranger.String()] {
		t.Fatalf("stored %d chats, want only the allow-listed one (kept: %v)", len(got), got[cfStranger.String()])
	}
}

// "ignorar" wins over both ways in: the corporate counterpart and the
// allow-list. Removing the mark lets intake resume from the next event, with
// no back-fill of what came while it stood.
func TestCustomerFilter_IgnoreWinsAndItsRemovalLetsIntakeResume(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})
	writeList(t, f.allowFile, cfStranger.User)
	writeList(t, f.ignoreFile, cfStranger.User, cfCustomer.User)

	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-ign-allow-1"), testLogger())
	handleMessage(client, ms, textEvent(cfCustomer, cfCustomer, "cf-ign-corp-1"), testLogger())
	if chats, msgs := countRows(t, ms); chats != 0 || msgs != 0 {
		t.Fatalf("an ignored chat reached the store: chats=%d messages=%d", chats, msgs)
	}

	writeList(t, f.ignoreFile) // both marks removed
	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-ign-allow-2"), testLogger())
	handleMessage(client, ms, textEvent(cfCustomer, cfCustomer, "cf-ign-corp-2"), testLogger())

	if chats, msgs := countRows(t, ms); chats != 2 || msgs != 2 {
		t.Fatalf("after the marks were removed: chats=%d messages=%d, want 2 and 2 (no back-fill)", chats, msgs)
	}
}

// Only an exact number counts: a name, a part of a number or a number with
// one digit more in the allow-list keeps nothing. The old form of a mobile
// number (no 9th digit) is the same number.
func TestCustomerFilter_AllowListCountsOnlyAnExactNumber(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t))
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})
	writeList(t, f.allowFile, "Invented Name", cfStranger.User[:10], cfStranger.User+"1", "invented company", cfOldFormPhone.User)

	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-exact-1"), testLogger())
	newForm := types.JID{User: "5500987650003", Server: types.DefaultUserServer}
	handleMessage(client, ms, textEvent(newForm, newForm, "cf-exact-2"), testLogger())

	got := storedChats(t, ms)
	if len(got) != 1 || !got[newForm.String()] {
		t.Fatalf("stored %d chats, want only the exact number's (kept: %v)", len(got), got[newForm.String()])
	}
}

// Note-to-self is never kept: the paired account's own chat is dropped,
// though its number talks to the corporate one and even when it is listed.
// By number, by its lid and in a history sync.
func TestCustomerFilter_NoteToSelfIsNeverKept(t *testing.T) {
	self := types.JID{User: "5500987650009", Server: types.DefaultUserServer}
	selfLID := types.JID{User: "900000000000009", Server: types.HiddenUserServer}
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String(), self.String()))
	writeList(t, f.allowFile, self.User)
	ms := newTestMessageStore(t)
	client := newTestClientWithSelf(&mockLIDStore{pnByLID: map[types.JID]types.JID{selfLID: self}}, types.JID{User: self.User, Device: 3, Server: types.DefaultUserServer})
	lid := selfLID
	client.Store.LID = types.JID{User: lid.User, Device: 3, Server: types.HiddenUserServer}

	note := textEvent(self, self, "cf-self-1")
	note.Info.IsFromMe = true
	handleMessage(client, ms, note, testLogger())
	noteLID := textEvent(selfLID, selfLID, "cf-self-2")
	noteLID.Info.IsFromMe = true
	handleMessage(client, ms, noteLID, testLogger())
	handleHistorySync(client, ms, &events.HistorySync{Data: &waProto.HistorySync{
		SyncType:      waProto.HistorySync_INITIAL_BOOTSTRAP.Enum(),
		Conversations: []*waProto.Conversation{historyConversation(self, "cf-h-self"), historyConversation(cfCustomer, "cf-h-cust")},
	}}, testLogger())

	got := storedChats(t, ms)
	if len(got) != 1 || !got[cfCustomer.String()] {
		t.Fatalf("stored %d chats, want only the customer's (self kept: %v)", len(got), got[self.String()])
	}
}

// The device store follows the same rule: an allow-listed number's name is
// written, also when the number was dropped before it was listed; the
// account's own name and an ignored number's are not.
func TestCustomerFilter_DeviceStoreFollowsAllowListIgnoreAndSelf(t *testing.T) {
	self := types.JID{User: "5500987650009", Server: types.DefaultUserServer}
	ignoredCustomer := types.JID{User: "5500987650006", Server: types.DefaultUserServer}
	f := withCustomerFilter(t, newCorporateStore(t, self.String(), ignoredCustomer.String()))
	handleMessage(newTestClient(&mockLIDStore{}), newTestMessageStore(t), textEvent(cfStranger, cfStranger, "cf-dev-before"), testLogger())
	writeList(t, f.allowFile, cfStranger.User)
	writeList(t, f.ignoreFile, ignoredCustomer.User)
	inner := &recordingContacts{}
	id := types.JID{User: self.User, Device: 3, Server: types.DefaultUserServer}
	dev := &store.Device{ID: &id, Contacts: inner, LIDs: &mockLIDStore{}}
	f.wrapDeviceStore(dev)

	for _, u := range []types.JID{self, ignoredCustomer, cfStranger} {
		_, _, _ = dev.Contacts.PutPushName(context.Background(), u, "invented")
	}

	if len(inner.wrote) != 1 || inner.wrote[0] != cfStranger {
		t.Fatalf("device store got %d name writes, want 1, the allow-listed number's", len(inner.wrote))
	}
}

// markRemoved does what the project's remove command does to the state dir:
// it appends HMAC-SHA256(key, "pn:"+number) in hex to the dropped list.
func markRemoved(t *testing.T, stateDir, number string) {
	t.Helper()
	key, err := os.ReadFile(filepath.Join(stateDir, "customer-filter.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte("pn:" + number))
	fh, err := os.OpenFile(filepath.Join(stateDir, "customer-filter.dropped"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	if _, err := fh.WriteString(hex.EncodeToString(m.Sum(nil)) + "\n"); err != nil {
		t.Fatal(err)
	}
}

// Fabrício removes a listed number: the command takes it off the allow-list
// and marks it dropped. A running bridge stops its intake from the next
// event, also when the number has a corporate counterpart. Listing it again
// keeps it again, from that moment.
func TestCustomerFilter_RemovedNumberStopsIntakeInARunningBridge(t *testing.T) {
	state := t.TempDir()
	f := withCustomerFilterState(t, newCorporateStore(t, cfCustomer.String()), state)
	ms := newTestMessageStore(t)
	client := newTestClient(&mockLIDStore{})
	writeList(t, f.allowFile, cfCustomer.User, cfStranger.User)
	handleMessage(client, ms, textEvent(cfCustomer, cfCustomer, "cf-rm-1"), testLogger())
	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-rm-2"), testLogger())

	writeList(t, f.allowFile)
	markRemoved(t, state, cfCustomer.User)
	markRemoved(t, state, cfStranger.User)
	handleMessage(client, ms, textEvent(cfCustomer, cfCustomer, "cf-rm-3"), testLogger())
	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-rm-4"), testLogger())
	if _, msgs := countRows(t, ms); msgs != 2 {
		t.Fatalf("after removal: %d messages, want the 2 from before", msgs)
	}

	writeList(t, f.allowFile, cfStranger.User)
	handleMessage(client, ms, textEvent(cfStranger, cfStranger, "cf-rm-5"), testLogger())
	if _, msgs := countRows(t, ms); msgs != 3 {
		t.Fatalf("listed again: %d messages, want 3", msgs)
	}
}

// The one normal form, as shared cases: testdata/normal_form_cases.tsv is read
// here and by the personal instance's command that writes the allow-list and
// the ignore file (visie-brasil wa/personal/test_lists.py, at the commit it
// pins). A change to normalNumber that is not made in both breaks one of the
// two tests. Every number in the file is invented (area code 00, or a
// fictional 555-01xx number).
func TestNormalNumber_SharedCases(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "normal_form_cases.tsv"))
	if err != nil {
		t.Fatalf("shared cases: %v", err)
	}
	n := 0
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 2 {
			t.Fatalf("shared cases line %d: want <given>TAB<normal form>", i+1)
		}
		if got := normalNumber(f[0]); got != f[1] {
			t.Errorf("shared cases line %d: normalNumber = %q, want %q", i+1, got, f[1])
		}
		n++
	}
	if n < 5 {
		t.Fatalf("shared cases: %d cases, want at least 5", n)
	}
}
