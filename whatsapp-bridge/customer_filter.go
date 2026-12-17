package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// The Customer filter (visie-brasil ADR-1002). OFF unless
// WHATSAPP_CUSTOMER_FILTER=1; the corporate instance never sets it.
//
// With it on, a chat is kept only if it is a direct chat AND its number has a
// direct chat in the corporate store (read only). Everything else is dropped
// at intake, before any write and before any line that names it.

// activeCustomerFilter is nil when the filter is off.
var activeCustomerFilter *customerFilter

type customerFilter struct {
	corporateDB string
	ignoreFile  string // Fabrício's "ignorar" marks: one number per line
	allowFile   string // the numbers Fabrício names: one number per line

	mu          sync.Mutex
	corporate   map[string]bool // normal-form numbers
	loadedAt    time.Time
	ignored     map[string]bool // normal-form numbers
	ignoreStamp string          // size and mtime of the ignore file as read
	allowed     map[string]bool // normal-form numbers
	allowStamp  string          // size and mtime of the allow-list as read

	// A chat dropped once is not kept later, also after a restart. The list
	// holds keyed digests (HMAC-SHA256 under a random key in the same
	// directory), never a number: it can answer "was this dropped?" for a
	// number in hand, and it cannot list the numbers.
	stateDir string
	key      []byte
	dropped  map[string]bool // hex digests
	// size and mtime of the dropped list as last read: the project's remove
	// command appends to it while the bridge runs.
	droppedStamp string

	// Nothing is dropped silently: the log holds a count of dropped events,
	// with no identifier, at most once a minute and after each history sync.
	pendingDrops int
	totalDrops   int
	lastDropLine time.Time
	saveFailures int // dropped digests the state dir did not take
	readFailures int // reads of the corporate store, a list or the dropped list that failed
}

const dropLineEvery = time.Minute

const (
	droppedFileName = "customer-filter.dropped"
	keyFileName     = "customer-filter.key"
)

// corporateRefresh bounds how stale the corporate set may be: a new customer
// of the corporate number is seen within this time.
const corporateRefresh = 30 * time.Second

// corporateRecheck: a drop is for good, so before a number is dropped the
// corporate set is read again when it is older than this.
const corporateRecheck = 2 * time.Second

func newCustomerFilter(corporateDB, ignoreFile, allowFile, stateDir string) (*customerFilter, error) {
	f := &customerFilter{corporateDB: corporateDB, ignoreFile: ignoreFile, allowFile: allowFile, stateDir: stateDir}
	if err := f.loadDropped(); err != nil {
		return nil, err
	}
	if err := f.reloadCorporate(); err != nil {
		return nil, err
	}
	if err := f.reloadLists(); err != nil {
		return nil, err
	}
	return f, nil
}

// refresh re-reads the corporate set when it is older than corporateRefresh,
// and the ignore file when it changed. A read that fails keeps the sets as
// they were: a refresh never admits more than the last good read. Called with
// f.mu held.
func (f *customerFilter) refresh() {
	if time.Since(f.loadedAt) > corporateRefresh {
		if err := f.reloadCorporate(); err != nil {
			f.readFailures++
		}
	}
	if err := f.reloadLists(); err != nil {
		f.readFailures++
	}
	if err := f.mergeDropped(); err != nil {
		f.readFailures++
	}
}

// mergeDropped adds to the dropped set what another process appended to the
// dropped list (a number Fabrício removed from the allow-list) since the last
// read. Nothing leaves the set.
func (f *customerFilter) mergeDropped() error {
	path := filepath.Join(f.stateDir, droppedFileName)
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("customer filter: read dropped list: %w", err)
	}
	stamp := fmt.Sprintf("%d/%d", st.Size(), st.ModTime().UnixNano())
	if stamp == f.droppedStamp {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("customer filter: read dropped list: %w", err)
	}
	for _, line := range strings.Fields(string(data)) {
		f.dropped[line] = true
	}
	f.droppedStamp = stamp
	return nil
}

// reloadLists reads the ignore file and the allow-list when they changed.
func (f *customerFilter) reloadLists() error {
	ignored, istamp, err := readNumberList(f.ignoreFile, f.ignored, f.ignoreStamp)
	if err != nil {
		return fmt.Errorf("customer filter: read ignore file: %w", err)
	}
	f.ignored, f.ignoreStamp = ignored, istamp
	allowed, astamp, err := readNumberList(f.allowFile, f.allowed, f.allowStamp)
	if err != nil {
		return fmt.Errorf("customer filter: read allow-list: %w", err)
	}
	f.allowed, f.allowStamp = allowed, astamp
	return nil
}

// readNumberList reads a list of numbers when its size or mtime is not stamp;
// otherwise it gives prev back. A missing file is an empty list. Lines are
// numbers in any form normalNumber takes ('+', a JID suffix); '#' starts a
// comment. A line that is not a number counts for nothing.
func readNumberList(path string, prev map[string]bool, stamp string) (map[string]bool, string, error) {
	if path == "" {
		return map[string]bool{}, "", nil
	}
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, "", nil
	}
	if err != nil {
		return prev, stamp, err
	}
	now := fmt.Sprintf("%d/%d", st.Size(), st.ModTime().UnixNano())
	if prev != nil && now == stamp {
		return prev, stamp, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return prev, stamp, err
	}
	set := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "+"))
		line = strings.SplitN(line, "@", 2)[0]
		if n := normalNumber(line); n != "" {
			set[n] = true
		}
	}
	return set, now, nil
}

// reloadCorporate reads the corporate store's direct chats, read only.
func (f *customerFilter) reloadCorporate() error {
	db, err := sql.Open("sqlite3", "file:"+f.corporateDB+"?mode=ro")
	if err != nil {
		return fmt.Errorf("customer filter: open corporate store: %w", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT jid FROM chats WHERE jid LIKE '%@` + types.DefaultUserServer + `'`)
	if err != nil {
		return fmt.Errorf("customer filter: read corporate store: %w", err)
	}
	defer func() { _ = rows.Close() }()
	set := make(map[string]bool)
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return fmt.Errorf("customer filter: read corporate store: %w", err)
		}
		if n := normalNumber(strings.SplitN(jid, "@", 2)[0]); n != "" {
			set[n] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("customer filter: read corporate store: %w", err)
	}
	f.corporate = set
	f.loadedAt = time.Now()
	return nil
}

// normalNumber is the one form numbers are compared in: digits only, with no
// device or agent part, and a Brazilian mobile number (55, area code, then a
// local part that starts 6-9) with its 9th digit. WhatsApp still keys some
// older Brazilian accounts without the 9, so one person can carry either form.
// A landline (local part 2-5) is left as it is.
func normalNumber(user string) string {
	n := numberPart(user)
	if len(n) == 12 && strings.HasPrefix(n, "55") && n[4] >= '6' && n[4] <= '9' {
		n = n[:4] + "9" + n[4:]
	}
	return n
}

func numberPart(user string) string {
	if i := strings.IndexAny(user, ".:"); i >= 0 {
		user = user[:i]
	}
	var b strings.Builder
	for _, r := range user {
		if r < '0' || r > '9' {
			return ""
		}
		b.WriteRune(r)
	}
	return b.String()
}

// admitChat says whether a chat may be written. chat is the chat as resolved
// to a phone JID when it could be; lid is the lid it came as, or empty; self
// is the paired account's own number in normal form, or empty. A filter that
// is off (nil) admits everything.
func (f *customerFilter) admitChat(chat, lid types.JID, self string) bool {
	if f == nil {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.admitLocked(chat, lid, self) {
		return true
	}
	f.pendingDrops++
	f.totalDrops++
	return false
}

// logDrops writes the count of events dropped since the last such line, and
// nothing else: no chat, number, lid or id. Without force it writes at most
// once per dropLineEvery.
func (f *customerFilter) logDrops(logger waLog.Logger, force bool) {
	if f == nil {
		return
	}
	f.mu.Lock()
	n, total := f.pendingDrops, f.totalDrops
	saves, reads := f.saveFailures, f.readFailures
	due := (n > 0 || saves > 0 || reads > 0) && (force || time.Since(f.lastDropLine) >= dropLineEvery)
	if due {
		f.pendingDrops, f.saveFailures, f.readFailures = 0, 0, 0
		f.lastDropLine = time.Now()
	}
	f.mu.Unlock()
	if !due {
		return
	}
	if n > 0 {
		logger.Infof("customer filter: dropped %d events (%d since start); not stored, not named", n, total)
	}
	if saves > 0 {
		// Kept in memory, so the chat stays dropped until a restart.
		logger.Errorf("customer filter: could not save %d dropped chats to the state dir; they stay dropped until a restart", saves)
	}
	if reads > 0 {
		logger.Errorf("customer filter: could not read the corporate store, a list or the dropped list %d times; the last good read is kept", reads)
	}
}

// admitLocked is the rule, in order: a group or an unresolved lid is dropped;
// the account's own chat (note-to-self) is dropped; an "ignorar" mark drops;
// a number on the allow-list is kept; a chat dropped before stays dropped; a
// number with a corporate counterpart is kept; anything else is dropped, and
// remembered.
func (f *customerFilter) admitLocked(chat, lid types.JID, self string) bool {
	if chat.Server == types.HiddenUserServer {
		// Unresolved: dropped, and remembered by its lid.
		f.drop("lid:" + chat.User)
		return false
	}
	if chat.Server != types.DefaultUserServer {
		return false // a group, a broadcast, a newsletter: never kept
	}
	keep, remember := f.ruleLocked(normalNumber(chat.User), lid.User, self, true)
	if remember {
		f.drop("pn:" + normalNumber(chat.User))
	}
	return keep
}

// ruleLocked is the number part of the rule, shared by the chat gate
// (admitLocked) and the device-store gate (admitUser). n is the number in
// normal form; lid is the lid user the chat came as, or empty; self is the
// account's own number. remember says the drop is for good. With recheck, a
// number not in the corporate set reads the corporate store again before it
// is dropped. Called with f.mu held.
func (f *customerFilter) ruleLocked(n, lid, self string, recheck bool) (keep, remember bool) {
	if n == "" || n == self {
		return false, false
	}
	f.refresh()
	if f.ignored[n] {
		// "ignorar" wins, and is not remembered as a drop: removing the mark
		// lets intake resume.
		return false, false
	}
	if f.allowed[n] {
		// A number Fabrício names is kept from the moment it is listed,
		// also when it was dropped before.
		return true, false
	}
	if f.dropped[f.digest("pn:"+n)] {
		return false, false
	}
	if lid != "" && f.dropped[f.digest("lid:"+lid)] {
		// Dropped once as an unresolved lid: the number it resolves to now
		// is dropped with it.
		return false, true
	}
	if recheck && !f.corporate[n] && time.Since(f.loadedAt) > corporateRecheck {
		if err := f.reloadCorporate(); err != nil {
			f.readFailures++
		}
	}
	if !f.corporate[n] {
		return false, true
	}
	return true, false
}

// digest is the keyed digest the dropped list holds for a key.
func (f *customerFilter) digest(k string) string {
	m := hmac.New(sha256.New, f.key)
	m.Write([]byte(k))
	return hex.EncodeToString(m.Sum(nil))
}

// drop remembers a dropped chat, in memory and in the dropped file. Called
// with f.mu held. When the file cannot be written the chat stays dropped for
// this run.
func (f *customerFilter) drop(k string) {
	d := f.digest(k)
	if f.dropped[d] {
		return
	}
	f.dropped[d] = true
	fh, err := os.OpenFile(filepath.Join(f.stateDir, droppedFileName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		f.saveFailures++
		return
	}
	_, werr := fh.WriteString(d + "\n")
	if cerr := fh.Close(); werr != nil || cerr != nil {
		f.saveFailures++
	}
}

// loadDropped reads the key (made on first start) and the dropped list.
func (f *customerFilter) loadDropped() error {
	if err := os.MkdirAll(f.stateDir, 0o700); err != nil {
		return fmt.Errorf("customer filter: state dir: %w", err)
	}
	keyPath := filepath.Join(f.stateDir, keyFileName)
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return fmt.Errorf("customer filter: make key: %w", err)
		}
		if err := os.WriteFile(keyPath, key, 0o600); err != nil {
			return fmt.Errorf("customer filter: write key: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("customer filter: read key: %w", err)
	}
	if len(key) != 32 {
		return fmt.Errorf("customer filter: key file is %d bytes, want 32", len(key))
	}
	f.key = key
	f.dropped = map[string]bool{}
	data, err := os.ReadFile(filepath.Join(f.stateDir, droppedFileName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("customer filter: read dropped list: %w", err)
	}
	for _, line := range strings.Fields(string(data)) {
		f.dropped[line] = true
	}
	return nil
}

// admitMessage gates a live message by its chat. A lid chat resolves by the
// message's alt (SenderAlt in, RecipientAlt out), then the LID store.
func (f *customerFilter) admitMessage(client *whatsmeow.Client, info types.MessageInfo) bool {
	if f == nil {
		return true
	}
	alt := info.SenderAlt
	if info.IsFromMe {
		alt = info.RecipientAlt
	}
	return f.admitChat(silentPhoneJID(client, info.Chat, alt), lidOf(info.Chat), selfNumber(client))
}

// admitHistoryChat gates one history-sync conversation. A JID that did not
// parse is dropped. History carries no alt: a lid chat resolves by the LID
// store or is dropped.
func (f *customerFilter) admitHistoryChat(client *whatsmeow.Client, chat types.JID, parseErr error) bool {
	if f == nil {
		return true
	}
	if parseErr != nil {
		return false
	}
	return f.admitChat(silentPhoneJID(client, chat, types.EmptyJID), lidOf(chat), selfNumber(client))
}

// admitCall gates a call by its chat: a group call is dropped, and a direct
// call is the caller's chat.
func (f *customerFilter) admitCall(client *whatsmeow.Client, meta types.BasicCallMeta, isGroup bool) bool {
	if f == nil {
		return true
	}
	if isGroup || !meta.GroupJID.IsEmpty() {
		return f.admitChat(types.NewJID("", types.GroupServer), types.EmptyJID, "") // dropped, and counted
	}
	caller := meta.CallCreator
	if caller.IsEmpty() {
		caller = meta.From
	}
	caller = caller.ToNonAD()
	return f.admitChat(silentPhoneJID(client, caller, types.EmptyJID), lidOf(caller), selfNumber(client))
}

// selfNumber is the paired account's own number in normal form, or empty
// before pairing.
func selfNumber(client *whatsmeow.Client) string {
	if client == nil {
		return ""
	}
	return deviceNumber(client.Store)
}

func deviceNumber(dev *store.Device) string {
	if dev == nil || dev.ID == nil {
		return ""
	}
	return normalNumber(dev.ID.User)
}

// silentPhoneJID resolves a lid chat to its phone JID, as resolveLIDChat
// does, but writes no log line: the gate runs before a chat is known to be
// kept. An unresolved lid chat comes back as is, and admitChat drops it.
func silentPhoneJID(client *whatsmeow.Client, chat, alt types.JID) types.JID {
	if chat.Server != types.HiddenUserServer {
		return chat
	}
	if !alt.IsEmpty() && alt.Server == types.DefaultUserServer {
		return alt.ToNonAD()
	}
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), chat.ToNonAD()); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD()
		}
	}
	return chat
}

// lidOf returns chat when it is a lid, or the empty JID.
func lidOf(chat types.JID) types.JID {
	if chat.Server == types.HiddenUserServer {
		return chat.ToNonAD()
	}
	return types.EmptyJID
}

// customerFilterFromEnv reads the switch:
//
//	WHATSAPP_CUSTOMER_FILTER=1                 turn the filter on (unset or 0: off)
//	WHATSAPP_CUSTOMER_FILTER_CORPORATE_DB      the corporate messages.db, read only; required
//	WHATSAPP_CUSTOMER_FILTER_IGNORE_FILE       "ignorar" marks (default store/customer-filter.ignore)
//	WHATSAPP_CUSTOMER_FILTER_ALLOW_FILE        numbers Fabrício names (default store/customer-filter.allow)
//	WHATSAPP_CUSTOMER_FILTER_STATE_DIR         key and dropped list (default store)
//
// On, it fails closed: an unknown value, or a corporate store that is missing
// or unreadable, is an error, and the bridge does not start.
func customerFilterFromEnv() (*customerFilter, error) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("WHATSAPP_CUSTOMER_FILTER")))
	switch raw {
	case "", "0", "false", "no", "off":
		return nil, nil
	case "1", "true", "on":
	default:
		return nil, fmt.Errorf("WHATSAPP_CUSTOMER_FILTER=%q is not 0 or 1; not starting", raw)
	}
	db := strings.TrimSpace(os.Getenv("WHATSAPP_CUSTOMER_FILTER_CORPORATE_DB"))
	if db == "" {
		return nil, errors.New("WHATSAPP_CUSTOMER_FILTER=1 needs WHATSAPP_CUSTOMER_FILTER_CORPORATE_DB; not starting")
	}
	if st, err := os.Stat(db); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("customer filter: the corporate store is not a readable file; not starting")
	}
	stateDir := envOr("WHATSAPP_CUSTOMER_FILTER_STATE_DIR", "store")
	ignore := envOr("WHATSAPP_CUSTOMER_FILTER_IGNORE_FILE", filepath.Join(stateDir, "customer-filter.ignore"))
	allow := envOr("WHATSAPP_CUSTOMER_FILTER_ALLOW_FILE", filepath.Join(stateDir, "customer-filter.allow"))
	return newCustomerFilter(db, ignore, allow, stateDir)
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
