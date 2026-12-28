package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

const shutdownTimeout = 5 * time.Second

func Run(ctx context.Context, address string, handler http.Handler) error {
	if ctx == nil {
		return errors.New("se requiere un contexto HTTP")
	}
	if handler == nil {
		return errors.New("se requiere un handler HTTP")
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("no se pudo escuchar en %q: %w", address, err)
	}
	defer listener.Close()

	return Serve(ctx, listener, handler)
}

func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	if ctx == nil {
		return errors.New("se requiere un contexto HTTP")
	}
	if listener == nil {
		return errors.New("se requiere un listener HTTP")
	}
	if handler == nil {
		return errors.New("se requiere un handler HTTP")
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- server.Serve(listener)
	}()

	select {
	case err := <-serveResult:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("error al servir HTTP: %w", err)
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			serveErr := <-serveResult
			if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				return errors.Join(
					fmt.Errorf("no se pudo cerrar el servidor HTTP de forma gradual: %w", err),
					fmt.Errorf("error al servir HTTP: %w", serveErr),
				)
			}
			return fmt.Errorf("no se pudo cerrar el servidor HTTP de forma gradual: %w", err)
		}

		err := <-serveResult
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("error al servir HTTP: %w", err)
		}
		return nil
	}
}
