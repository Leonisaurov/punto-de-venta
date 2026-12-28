package keyenvelope

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
)

func TestEnvelopeRejectsUnsupportedBundleVersion(t *testing.T) {
	bundle, err := Generate()
	if err != nil {
		t.Fatalf("generate synthetic key bundle: %v", err)
	}
	defer bundle.Clear()
	const passphrase = "synthetic envelope version passphrase"
	payload := encode(bundle)
	defer clear(payload)
	payload[0]++

	recipient, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		t.Fatalf("create synthetic age recipient: %v", err)
	}
	recipient.SetWorkFactor(scryptWorkFactor)
	var envelope bytes.Buffer
	writer, err := age.Encrypt(&envelope, recipient)
	if err != nil {
		t.Fatalf("encrypt synthetic unsupported-version fixture: %v", err)
	}
	if _, err := writer.Write(payload); err != nil {
		t.Fatalf("write synthetic unsupported-version fixture: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close synthetic unsupported-version fixture: %v", err)
	}
	if _, err := Open(envelope.Bytes(), passphrase); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("unsupported bundle version error = %v; want ErrInvalidEnvelope", err)
	}
}

func TestStoreNewDoesNotReplaceExistingEnvelope(t *testing.T) {
	bundle, err := Generate()
	if err != nil {
		t.Fatalf("generate synthetic key bundle: %v", err)
	}
	defer bundle.Clear()
	path := filepath.Join(t.TempDir(), "owner.age")
	original := []byte("synthetic existing file")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatalf("create existing envelope fixture: %v", err)
	}
	if err := StoreNew(path, bundle, "synthetic passphrase"); err == nil {
		t.Fatal("StoreNew replaced an existing envelope")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("existing envelope changed: read error %v", err)
	}
}
