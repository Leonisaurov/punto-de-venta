package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/Leonisaurov/punto-de-venta/internal/httpapi"
	"github.com/Leonisaurov/punto-de-venta/internal/server"
)

var buildVersion = "dev"

func main() {
	if err := run(); err != nil {
		log.Printf("No se pudo iniciar Punto de Venta: %v", err)
		os.Exit(1)
	}
}

func run() error {
	mode := flag.String("mode", "", "modo de funcionamiento (solo demo)")
	address := flag.String("listen", "127.0.0.1:8080", "dirección de escucha (solo IP loopback)")
	flag.Parse()

	if err := validateMode(*mode); err != nil {
		return err
	}
	if err := validateDemoListenAddress(*address); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return server.Run(ctx, *address, httpapi.NewHandler(buildVersion))
}

func validateMode(mode string) error {
	if mode != "demo" {
		return errors.New("solo está implementado el modo demo; use -mode=demo")
	}
	return nil
}

func validateDemoListenAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("dirección de escucha no válida: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("el modo demo solo puede escuchar en una dirección IP loopback")
	}
	return nil
}
