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
	URL                  string `json:"url"`
	RootCertificatePath  string `json:"root_certificate_path"`
	ActorID              string `json:"actor_id"`
	CredentialID         string `json:"credential_id"`
	Password             string `json:"password"`
	ReadOnlyCredentialID string `json:"read_only_credential_id"`
	ReadOnlyPassword     string `json:"read_only_password"`
}

var serveFixture = func(application *app.Application, ctx context.Context, ready func(app.SyntheticInfo) error, _ string) error {
	return application.RunWithReady(ctx, ready)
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
	readOnlyPassword, err := newSecret()
	if err != nil {
		return err
	}
	for actorPassword == storagePassphrase || actorPassword == readOnlyPassword {
		actorPassword, err = newSecret()
		if err != nil {
			return err
		}
	}
	for readOnlyPassword == storagePassphrase || readOnlyPassword == actorPassword {
		readOnlyPassword, err = newSecret()
		if err != nil {
			return err
		}
	}
	if _, err := application.InitializeSynthetic(ctx, app.SyntheticSetup{
		StoragePassphrase: storagePassphrase, ActorPassword: actorPassword, ReadOnlyTestPassword: readOnlyPassword, ConfirmInitialization: true,
		ConfirmOwnerEnrollment: func(app.SyntheticInfo) (bool, error) { return true, nil },
	}); err != nil {
		return err
	}
	return serveFixture(application, ctx, func(info app.SyntheticInfo) error {
		return json.NewEncoder(os.Stdout).Encode(browserFixture{
			URL: info.URL, RootCertificatePath: info.RootCertificatePath,
			ActorID: info.ActorID, CredentialID: info.CredentialID, Password: actorPassword,
			ReadOnlyCredentialID: info.ReadOnlyCredentialID, ReadOnlyPassword: readOnlyPassword,
		})
	}, actorPassword)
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
