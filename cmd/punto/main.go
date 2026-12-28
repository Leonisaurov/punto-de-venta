package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/Leonisaurov/punto-de-venta/internal/app"
)

var buildVersion = "dev"

func main() {
	if err := run(); err != nil {
		log.Printf("No se pudo iniciar Punto de Venta: %v", err)
		os.Exit(1)
	}
}

func run() (runErr error) {
	mode := flag.String("mode", "", "modo de funcionamiento (solo demo)")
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

	return application.Run(ctx)
}
