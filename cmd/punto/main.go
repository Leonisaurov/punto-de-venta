package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"unicode/utf8"

	"github.com/Leonisaurov/punto-de-venta/internal/app"
	"golang.org/x/term"
)

var buildVersion = "dev"

func main() {
	if err := run(); err != nil {
		log.Printf("No se pudo iniciar Punto de Venta: %v", err)
		os.Exit(1)
	}
}

func run() (runErr error) {
	mode := flag.String("mode", "", "modo de funcionamiento (demo o synthetic)")
	address := flag.String("listen", "127.0.0.1:8080", "dirección de escucha (solo IP loopback)")
	flag.Parse()

	executablePath, err := os.Executable()
	if err != nil {
		return app.ErrInvalidPath
	}
	application, err := app.Compose(app.Config{
		Mode:           app.Mode(*mode),
		ListenAddress:  *address,
		Version:        buildVersion,
		ExecutablePath: executablePath,
	})
	if err != nil {
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, application.Close())
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if applicationMode := app.Mode(*mode); applicationMode == app.ModeSynthetic {
		return runSynthetic(ctx, application)
	}

	return application.Run(ctx)
}

func runSynthetic(ctx context.Context, application *app.Application) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("el setup sintético requiere una terminal local interactiva")
	}
	confirmed, err := confirmTerminalAction("Se creará una instalación temporal cifrada con datos ficticios. Escribe CREAR para continuar: ", "CREAR")
	if err != nil {
		return err
	}
	if !confirmed {
		return app.ErrInitializationConfirmationRequired
	}
	storagePassphrase, err := readTerminalSecret("Frase para desbloquear el almacenamiento: ")
	if err != nil {
		return err
	}
	defer clear(storagePassphrase)
	storageConfirmation, err := readTerminalSecret("Repite la frase de almacenamiento: ")
	if err != nil {
		clear(storagePassphrase)
		return err
	}
	if !bytes.Equal(storagePassphrase, storageConfirmation) {
		clear(storageConfirmation)
		clear(storagePassphrase)
		return errors.New("las frases de almacenamiento no coinciden")
	}
	clear(storageConfirmation)

	actorPassword, err := readTerminalSecret("Contraseña del actor sintético: ")
	if err != nil {
		clear(storagePassphrase)
		return err
	}
	defer clear(actorPassword)
	actorConfirmation, err := readTerminalSecret("Repite la contraseña del actor: ")
	if err != nil {
		clear(actorPassword)
		clear(storagePassphrase)
		return err
	}
	if !bytes.Equal(actorPassword, actorConfirmation) {
		clear(actorConfirmation)
		clear(actorPassword)
		clear(storagePassphrase)
		return errors.New("las contraseñas del actor no coinciden")
	}
	clear(actorConfirmation)
	if !utf8.Valid(actorPassword) || utf8.RuneCount(actorPassword) < 15 {
		clear(actorPassword)
		clear(storagePassphrase)
		return errors.New("la contraseña debe tener al menos 15 caracteres")
	}
	if bytes.Equal(storagePassphrase, actorPassword) {
		clear(actorPassword)
		clear(storagePassphrase)
		return app.ErrSyntheticSecretsMustDiffer
	}

	info, err := application.InitializeSynthetic(ctx, app.SyntheticSetup{
		StoragePassphrase: string(storagePassphrase), ActorPassword: string(actorPassword),
		ConfirmInitialization: true,
		ConfirmOwnerEnrollment: func(info app.SyntheticInfo) (bool, error) {
			fmt.Fprintf(os.Stdout, "\nActor sintético seleccionado: %s\nIdentificador de acceso: %s\n", info.ActorID, info.CredentialID)
			return confirmTerminalAction("Escribe VINCULAR para enrolar este actor como primer propietario: ", "VINCULAR")
		},
	})
	clear(storagePassphrase)
	clear(actorPassword)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "\nActor sintético: %s\nIdentificador de acceso: %s\n", info.ActorID, info.CredentialID)
	fmt.Fprintf(os.Stdout, "Certificado raíz público: %s\nHuella SHA-256: %s\n", info.RootCertificatePath, info.RootFingerprint)
	fmt.Fprintln(os.Stdout, "Antes de escribir la contraseña, importa manualmente ese certificado en el navegador y compara la huella mostrada aquí. No aceptes advertencias ni instales certificados automáticamente.")
	return application.RunWithReady(ctx, func(info app.SyntheticInfo) error {
		fmt.Fprintf(os.Stdout, "HTTPS local: %s\n", info.URL)
		fmt.Fprintln(os.Stdout, "Solo escucha en 127.0.0.1. Pulsa Ctrl+C para cerrar y eliminar esta instalación temporal.")
		return nil
	})
}

func confirmTerminalAction(prompt, expected string) (bool, error) {
	value, err := readTerminalSecret(prompt)
	if err != nil {
		return false, err
	}
	confirmed := bytes.Equal(value, []byte(expected))
	clear(value)
	return confirmed, nil
}

func readTerminalSecret(prompt string) ([]byte, error) {
	fmt.Fprint(os.Stderr, prompt)
	value, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		clear(value)
		return nil, errors.New("no se pudo leer la entrada local sin eco")
	}
	return value, nil
}
