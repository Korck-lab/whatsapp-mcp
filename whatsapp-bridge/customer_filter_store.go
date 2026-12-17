package main

import (
	"context"
	"time"

	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

// whatsmeow keeps its own device store (store/whatsapp.db) and writes into
// it, outside the event handler, the names of every contact it sees (push
// names, business names, the address book from app state), every chat's
// settings (mute, pin, archive), message secrets and privacy tokens. With the
// Customer filter on, those writes pass the same rule as a chat. A write the
// rule refuses is skipped as if done: whatsmeow does not need a stranger's
// name to work. Signal sessions, identity keys and the lid map are not
// filtered: the protocol needs them to decrypt and to resolve a lid.

// wrapDeviceStore puts the filter in front of the device store's name
// writes. A nil filter leaves the store as it is.
func (f *customerFilter) wrapDeviceStore(dev *store.Device) {
	if f == nil || dev == nil {
		return
	}
	dev.Contacts = &filteredContacts{ContactStore: dev.Contacts, f: f, dev: dev}
	if dev.ChatSettings != nil {
		dev.ChatSettings = &filteredChatSettings{ChatSettingsStore: dev.ChatSettings, f: f, dev: dev}
	}
	if dev.MsgSecrets != nil {
		dev.MsgSecrets = &filteredMsgSecrets{MsgSecretStore: dev.MsgSecrets, f: f, dev: dev}
	}
	if dev.PrivacyTokens != nil {
		dev.PrivacyTokens = &filteredPrivacyTokens{PrivacyTokenStore: dev.PrivacyTokens, f: f, dev: dev}
	}
}

// admitUser says whether data keyed by one user (or chat) may be written. It
// applies the chat rule (admitLocked), but it never marks a chat dropped and
// never counts: a name can arrive before the lid of a customer resolves.
func (f *customerFilter) admitUser(dev *store.Device, user types.JID) bool {
	if f == nil {
		return true
	}
	user = user.ToNonAD()
	lid := ""
	if user.Server == types.HiddenUserServer {
		if dev == nil || dev.LIDs == nil {
			return false
		}
		pn, err := dev.LIDs.GetPNForLID(context.Background(), user)
		if err != nil || pn.IsEmpty() {
			return false
		}
		lid = user.User
		user = pn.ToNonAD()
	}
	if user.Server != types.DefaultUserServer {
		return false
	}
	n := normalNumber(user.User)
	if n == "" || n == deviceNumber(dev) {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refresh()
	if f.ignored[n] {
		return false
	}
	if f.allowed[n] {
		return true
	}
	if lid != "" && f.dropped[f.digest("lid:"+lid)] {
		return false
	}
	return !f.dropped[f.digest("pn:"+n)] && f.corporate[n]
}

type filteredContacts struct {
	store.ContactStore
	f   *customerFilter
	dev *store.Device
}

func (c *filteredContacts) PutPushName(ctx context.Context, user types.JID, pushName string) (bool, string, error) {
	if !c.f.admitUser(c.dev, user) {
		return false, "", nil
	}
	return c.ContactStore.PutPushName(ctx, user, pushName)
}

func (c *filteredContacts) PutBusinessName(ctx context.Context, user types.JID, businessName string) (bool, string, error) {
	if !c.f.admitUser(c.dev, user) {
		return false, "", nil
	}
	return c.ContactStore.PutBusinessName(ctx, user, businessName)
}

func (c *filteredContacts) PutContactName(ctx context.Context, user types.JID, fullName, firstName string) error {
	if !c.f.admitUser(c.dev, user) {
		return nil
	}
	return c.ContactStore.PutContactName(ctx, user, fullName, firstName)
}

func (c *filteredContacts) PutAllContactNames(ctx context.Context, contacts []store.ContactEntry) error {
	kept := make([]store.ContactEntry, 0, len(contacts))
	for _, e := range contacts {
		if c.f.admitUser(c.dev, e.JID) {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return c.ContactStore.PutAllContactNames(ctx, kept)
}

func (c *filteredContacts) PutManyRedactedPhones(ctx context.Context, entries []store.RedactedPhoneEntry) error {
	kept := make([]store.RedactedPhoneEntry, 0, len(entries))
	for _, e := range entries {
		if c.f.admitUser(c.dev, e.JID) {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return c.ContactStore.PutManyRedactedPhones(ctx, kept)
}

type filteredChatSettings struct {
	store.ChatSettingsStore
	f   *customerFilter
	dev *store.Device
}

func (c *filteredChatSettings) PutMutedUntil(ctx context.Context, chat types.JID, mutedUntil time.Time) error {
	if !c.f.admitUser(c.dev, chat) {
		return nil
	}
	return c.ChatSettingsStore.PutMutedUntil(ctx, chat, mutedUntil)
}

func (c *filteredChatSettings) PutPinned(ctx context.Context, chat types.JID, pinned bool) error {
	if !c.f.admitUser(c.dev, chat) {
		return nil
	}
	return c.ChatSettingsStore.PutPinned(ctx, chat, pinned)
}

func (c *filteredChatSettings) PutArchived(ctx context.Context, chat types.JID, archived bool) error {
	if !c.f.admitUser(c.dev, chat) {
		return nil
	}
	return c.ChatSettingsStore.PutArchived(ctx, chat, archived)
}

func (c *filteredChatSettings) PutWASARootSecretID(ctx context.Context, chat types.JID, id types.MessageID) error {
	if !c.f.admitUser(c.dev, chat) {
		return nil
	}
	return c.ChatSettingsStore.PutWASARootSecretID(ctx, chat, id)
}

type filteredMsgSecrets struct {
	store.MsgSecretStore
	f   *customerFilter
	dev *store.Device
}

func (m *filteredMsgSecrets) PutMessageSecrets(ctx context.Context, inserts []store.MessageSecretInsert) error {
	kept := make([]store.MessageSecretInsert, 0, len(inserts))
	for _, i := range inserts {
		if m.f.admitUser(m.dev, i.Chat) {
			kept = append(kept, i)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return m.MsgSecretStore.PutMessageSecrets(ctx, kept)
}

func (m *filteredMsgSecrets) PutMessageSecret(ctx context.Context, chat, sender types.JID, id types.MessageID, secret []byte) error {
	if !m.f.admitUser(m.dev, chat) {
		return nil
	}
	return m.MsgSecretStore.PutMessageSecret(ctx, chat, sender, id, secret)
}

// filteredPrivacyTokens keeps a customer's privacy token only. The token is
// needed to send to a contact, and this bridge never sends.
type filteredPrivacyTokens struct {
	store.PrivacyTokenStore
	f   *customerFilter
	dev *store.Device
}

func (p *filteredPrivacyTokens) PutPrivacyTokens(ctx context.Context, tokens ...store.PrivacyToken) error {
	kept := make([]store.PrivacyToken, 0, len(tokens))
	for _, tk := range tokens {
		if p.f.admitUser(p.dev, tk.User) {
			kept = append(kept, tk)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return p.PrivacyTokenStore.PutPrivacyTokens(ctx, kept...)
}
