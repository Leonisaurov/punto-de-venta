package main

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/app"
)

func TestValidateDemoListenAddress(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name    string
		address string
		wantErr bool
	}{
		{name: "IPv4 loopback", address: "127.0.0.1:8080"},
		{name: "IPv6 loopback", address: "[::1]:8080"},
		{name: "all interfaces", address: "0.0.0.0:8080", wantErr: true},
		{name: "host name", address: "localhost:8080", wantErr: true},
		{name: "missing host", address: ":8080", wantErr: true},
		{name: "missing port", address: "127.0.0.1", wantErr: true},
		{name: "nonnumeric port", address: "127.0.0.1:service", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (app.Config{
				Mode:           app.ModeDemo,
				ListenAddress:  test.address,
				Version:        "synthetic-test",
				ExecutablePath: filepath.Join(root, "punto"),
			}).Validate()
			if test.wantErr && err == nil {
				t.Fatal("expected an error")
			}
			if !test.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestModeMustBeExplicit(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name string
		mode string
		want error
	}{
		{name: "demo", mode: "demo"},
		{name: "missing", want: app.ErrInvalidMode},
		{name: "production is not implemented", mode: "production", want: app.ErrModeUnavailable},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (app.Config{
				Mode:           app.Mode(test.mode),
				ListenAddress:  "127.0.0.1:8080",
				Version:        "synthetic-test",
				ExecutablePath: filepath.Join(root, "punto"),
			}).Validate()
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("configuration error = %v, want %v", err, test.want)
			}
			if test.want == nil && err != nil {
				t.Fatalf("unexpected configuration error: %v", err)
			}
		})
	}
}
