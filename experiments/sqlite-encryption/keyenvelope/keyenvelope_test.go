package keyenvelope_test

import (
	"bytes"
	"encoding/base32"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/experiments/sqlite-encryption/keyenvelope"
)

func TestGenerateSealOpenAndRejectInvalidEnvelope(t *testing.T) {
	bundle, err := keyenvelope.Generate()
	if err != nil {
		t.Fatal("generate synthetic installation keys")
	}
	defer clearBundle(&bundle)

	second, err := keyenvelope.Generate()
	if err != nil {
		t.Fatal("generate second synthetic installation keys")
	}
	defer clearBundle(&second)
	if reflect.DeepEqual(bundle, second) {
		t.Fatal("independent key bundles unexpectedly match")
	}

	const ownerPassphrase = "synthetic owner passphrase"
	envelope, err := keyenvelope.Seal(bundle, ownerPassphrase)
	if err != nil {
		t.Fatalf("seal key bundle: %v", err)
	}
	opened, err := keyenvelope.Open(envelope, ownerPassphrase)
	if err != nil {
		t.Fatalf("open key bundle with correct passphrase: %v", err)
	}
	defer clearBundle(&opened)
	if !reflect.DeepEqual(opened, bundle) {
		t.Fatal("opened key bundle differs from original")
	}

	if _, err := keyenvelope.Open(envelope, "incorrect synthetic passphrase"); err == nil {
		t.Fatal("incorrect passphrase opened the key bundle")
	}

	corrupted := append([]byte(nil), envelope...)
	corrupted[len(corrupted)-1] ^= 0x01
	if _, err := keyenvelope.Open(corrupted, ownerPassphrase); err == nil {
		t.Fatal("corrupted authenticated envelope was accepted")
	}

	if _, err := keyenvelope.Open(nil, ownerPassphrase); err == nil {
		t.Fatal("missing recovery material unexpectedly opened")
	}
	if _, err := keyenvelope.Open(bytes.Repeat([]byte("x"), 65*1024), ownerPassphrase); err == nil {
		t.Fatal("oversized envelope was accepted")
	}

	oversizedKDF, ok := replaceFirst(envelope, []byte(" 16\n"), []byte(" 30\n"))
	if !ok {
		t.Fatal("synthetic age envelope did not expose its fixed scrypt work factor")
	}
	if _, err := keyenvelope.Open(oversizedKDF, ownerPassphrase); err == nil {
		t.Fatal("envelope with an excessive scrypt work factor was accepted")
	}
}

func TestPassphraseChangePreservesDatabaseKeyAndRecoveryPath(t *testing.T) {
	bundle, err := keyenvelope.Generate()
	if err != nil {
		t.Fatal("generate synthetic installation keys")
	}
	defer clearBundle(&bundle)

	const (
		ownerPassphrase    = "synthetic owner credential"
		newPassphrase      = "rotated synthetic owner credential"
		recoveryPassphrase = "independent offline recovery credential"
	)
	ownerPath := filepath.Join(t.TempDir(), "owner.age")
	if err := keyenvelope.StoreNew(ownerPath, bundle, ownerPassphrase); err != nil {
		t.Fatalf("store protected owner envelope: %v", err)
	}
	ownerEnvelope, err := os.ReadFile(ownerPath)
	if err != nil {
		t.Fatalf("read synthetic owner envelope: %v", err)
	}
	loaded, err := keyenvelope.Load(ownerPath, ownerPassphrase)
	if err != nil {
		t.Fatalf("load protected owner envelope: %v", err)
	}
	defer clearBundle(&loaded)
	if !reflect.DeepEqual(loaded, bundle) {
		t.Fatal("loaded owner envelope differs from generated keys")
	}
	recoveryEnvelope, err := keyenvelope.Seal(bundle, recoveryPassphrase)
	if err != nil {
		t.Fatalf("seal independent recovery envelope: %v", err)
	}

	changedEnvelope, err := keyenvelope.ChangePassphrase(ownerEnvelope, ownerPassphrase, newPassphrase)
	if err != nil {
		t.Fatalf("change owner passphrase: %v", err)
	}
	changed, err := keyenvelope.Open(changedEnvelope, newPassphrase)
	if err != nil {
		t.Fatalf("open rewrapped key bundle with new passphrase: %v", err)
	}
	defer clearBundle(&changed)
	if !reflect.DeepEqual(changed, bundle) {
		t.Fatal("passphrase change altered the installation key bundle")
	}
	if _, err := keyenvelope.Open(changedEnvelope, ownerPassphrase); err == nil {
		t.Fatal("old passphrase still opens the rewrapped envelope")
	}

	portableRecovery, err := keyenvelope.Open(recoveryEnvelope, recoveryPassphrase)
	if err != nil {
		t.Fatalf("open recovery envelope independently: %v", err)
	}
	defer clearBundle(&portableRecovery)
	if !reflect.DeepEqual(portableRecovery, bundle) {
		t.Fatal("recovery envelope does not preserve the original keys")
	}

	missingRecoveryPath := filepath.Join(t.TempDir(), "missing", "recovery.age")
	if _, err := keyenvelope.Load(missingRecoveryPath, recoveryPassphrase); err == nil {
		t.Fatal("missing recovery material unexpectedly unlocked the installation")
	}
	if _, err := os.Lstat(missingRecoveryPath); !os.IsNotExist(err) {
		t.Fatalf("loading absent recovery material created a replacement: %v", err)
	}
}

func TestGenerateIndependentOfflineRecoveryCredential(t *testing.T) {
	first, err := keyenvelope.GenerateRecoveryCredential()
	if err != nil {
		t.Fatal("generate first synthetic recovery credential")
	}
	second, err := keyenvelope.GenerateRecoveryCredential()
	if err != nil {
		t.Fatal("generate second synthetic recovery credential")
	}
	if first == second {
		t.Fatal("independent recovery credentials unexpectedly match")
	}
	decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(first)
	if err != nil || len(decoded) != 32 {
		t.Fatal("recovery credential is not an encoded 256-bit secret")
	}
	clear(decoded)
}

func replaceFirst(input, old, replacement []byte) ([]byte, bool) {
	if !bytes.Contains(input, old) {
		return nil, false
	}
	return bytes.Replace(input, old, replacement, 1), true
}

func clearBundle(bundle *keyenvelope.Bundle) {
	for i := range bundle.InstallationID {
		bundle.InstallationID[i] = 0
	}
	for i := range bundle.DatabaseKey {
		bundle.DatabaseKey[i] = 0
	}
	for i := range bundle.BackupAuthenticationKey {
		bundle.BackupAuthenticationKey[i] = 0
	}
}
