//go:build browserfixture

package main

import (
	"context"
	"os"

	"github.com/Leonisaurov/punto-de-venta/internal/app"
)

func init() {
	serveFixture = func(application *app.Application, ctx context.Context, ready func(app.SyntheticInfo) error, ownerPassword string) error {
		return application.RunBrowserFixture(ctx, ready, os.Stdin, ownerPassword)
	}
}
