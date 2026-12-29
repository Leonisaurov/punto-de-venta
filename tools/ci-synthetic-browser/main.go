package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"

	"github.com/Leonisaurov/punto-de-venta/internal/app"
)

type browserFixture struct {
	URL                 string `json:"url"`
	RootCertificatePath string `json:"root_certificate_path"`
	ActorID             string `json:"actor_id"`
	CredentialID        string `json:"credential_id"`
	Password            string `json:"password"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "synthetic browser fixture failed")
		os.Exit(1)
	}
}

func run() (runErr error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	executablePath, err := os.Executable()
	if err != nil {
		return err
	}
	application, err := app.Compose(app.Config{
		Mode: app.ModeSynthetic, ListenAddress: "127.0.0.1:0", Version: "synthetic-browser-test", ExecutablePath: executablePath,
	})
	if err != nil {
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, application.Close())
	}()

	storagePassphrase, err := newSecret()
	if err != nil {
		return err
	}
	actorPassword, err := newSecret()
	if err != nil {
		return err
	}
	for actorPassword == storagePassphrase {
		actorPassword, err = newSecret()
		if err != nil {
			return err
		}
	}
	info, err := application.InitializeSynthetic(ctx, app.SyntheticSetup{
		StoragePassphrase: storagePassphrase, ActorPassword: actorPassword, ConfirmInitialization: true,
		ConfirmOwnerEnrollment: func(app.SyntheticInfo) (bool, error) { return true, nil },
	})
	if err != nil {
		return err
	}
	return application.RunWithReady(ctx, func(info app.SyntheticInfo) error {
		return json.NewEncoder(os.Stdout).Encode(browserFixture{
			URL: info.URL, RootCertificatePath: info.RootCertificatePath,
			ActorID: info.ActorID, CredentialID: info.CredentialID, Password: actorPassword,
		})
	})
}

func newSecret() (string, error) {
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		clear(bytes[:])
		return "", err
	}
	secret := base64.RawURLEncoding.EncodeToString(bytes[:])
	clear(bytes[:])
	return secret, nil
}
