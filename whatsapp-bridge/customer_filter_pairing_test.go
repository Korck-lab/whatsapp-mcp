package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

// The pairing saves a new device, and that save makes the library install its
// own stores on it. These tests run on a real library database, so the save
// is the library's own; the accounts are invented and nothing speaks to
// WhatsApp.

// filteredTables are the four tables the Customer filter covers.
var filteredTables = []string{
	"whatsmeow_contacts",
	"whatsmeow_chat_settings",
	"whatsmeow_message_secrets",
	"whatsmeow_privacy_tokens",
}

func openLibraryDB(t *testing.T, path string) *sqlstore.Container {
	t.Helper()
	c, err := sqlstore.New(context.Background(), "sqlite3", "file:"+path+"?_foreign_keys=on", nil)
	if err != nil {
		t.Fatalf("open library database: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// pairInvented gives the device an account and saves it, as whatsmeow's
// pair-success handler does.
func pairInvented(t *testing.T, dev *store.Device, user string) {
	t.Helper()
	id := types.NewADJID(user, 0, 1)
	dev.ID = &id
	dev.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{1},
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	if err := dev.Save(context.Background()); err != nil {
		t.Fatalf("save the invented device: %v", err)
	}
}

// writeInsideAndOutside writes one row for the customer and one for the
// stranger through each of the four stores.
func writeInsideAndOutside(t *testing.T, dev *store.Device) {
	t.Helper()
	ctx := context.Background()
	for _, user := range []types.JID{cfCustomer, cfStranger} {
		_, _, contactErr := dev.Contacts.PutPushName(ctx, user, "invented")
		for name, err := range map[string]error{
			"contact":        contactErr,
			"chat settings":  dev.ChatSettings.PutArchived(ctx, user, true),
			"message secret": dev.MsgSecrets.PutMessageSecret(ctx, user, user, "id", make([]byte, 32)),
			"privacy token":  dev.PrivacyTokens.PutPrivacyTokens(ctx, store.PrivacyToken{User: user, Token: []byte{1}, Timestamp: time.Now()}),
		} {
			if err != nil {
				t.Fatalf("write a %s: %v", name, err)
			}
		}
	}
}

// wantOnlyTheCustomer reads the database file itself: in each of the four
// tables the account has the customer's row and no other.
func wantOnlyTheCustomer(t *testing.T, path string, dev *store.Device) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, table := range filteredTables {
		key := "their_jid"
		if table == "whatsmeow_chat_settings" || table == "whatsmeow_message_secrets" {
			key = "chat_jid"
		}
		var inside, all int
		err := db.QueryRow(`SELECT COUNT(CASE WHEN `+key+` = ? THEN 1 END), COUNT(*) FROM `+table+` WHERE our_jid IN (?, ?)`,
			cfCustomer.String(), dev.ID.String(), dev.ID.ToNonAD().String()).Scan(&inside, &all)
		if err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if inside != 1 || all != 1 {
			t.Errorf("%s holds %d rows, %d of the customer; want 1 and 1", table, all, inside)
		}
	}
}

// The process that pairs filters from the first write after the save, not
// only after its next start.
func TestCustomerFilter_HoldsThroughThePairing(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	path := filepath.Join(t.TempDir(), "whatsapp.db")
	dev := openLibraryDB(t, path).NewDevice()
	f.wrapDeviceStore(dev)

	pairInvented(t, dev, "5500987650009")
	writeInsideAndOutside(t, dev)

	wantOnlyTheCustomer(t, path, dev)
}

// Unlink and pair again inside one process: the library puts no-op stores on
// the deleted device and refuses to save it, so the second pairing is on a new
// device, and the filter holds for it from its first write.
func TestCustomerFilter_HoldsForASecondPairingInTheSameProcess(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	path := filepath.Join(t.TempDir(), "whatsapp.db")
	devices := filteredDevices{container: openLibraryDB(t, path), f: f}
	first, err := devices.first(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	pairInvented(t, first, "5500987650009")
	writeInsideAndOutside(t, first)
	wantOnlyTheCustomer(t, path, first)
	if err := first.Delete(context.Background()); err != nil {
		t.Fatalf("unlink: %v", err)
	}

	second := devices.fresh()
	pairInvented(t, second, "5500987650008")
	writeInsideAndOutside(t, second)

	wantOnlyTheCustomer(t, path, second)
}

// A restart after the pairing: the stored device comes back filtered.
func TestCustomerFilter_HoldsAfterARestart(t *testing.T) {
	f := withCustomerFilter(t, newCorporateStore(t, cfCustomer.String()))
	path := filepath.Join(t.TempDir(), "whatsapp.db")
	before := openLibraryDB(t, path)
	pairInvented(t, filteredDevices{container: before, f: f}.fresh(), "5500987650009")
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	dev, err := filteredDevices{container: openLibraryDB(t, path), f: f}.first(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if dev.ID == nil {
		t.Fatal("the paired device did not come back after the restart")
	}
	writeInsideAndOutside(t, dev)

	wantOnlyTheCustomer(t, path, dev)
}

// With the filter off, the Corporate instance's case, every row is stored.
func TestCustomerFilterOff_PairingStoresEveryRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "whatsapp.db")
	container := openLibraryDB(t, path)
	dev := filteredDevices{container: container}.fresh()
	pairInvented(t, dev, "5500987650009")
	if dev.Container != store.DeviceContainer(container) {
		t.Fatal("with the filter off the device has another container than the library's")
	}
	writeInsideAndOutside(t, dev)

	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, table := range filteredTables {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Errorf("%s holds %d rows, want 2", table, n)
		}
	}
}
