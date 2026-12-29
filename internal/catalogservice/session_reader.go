package catalogservice

import (
	"context"
	"database/sql"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

type SessionCatalog struct {
	Categories []catalog.Category
	Products   []catalog.Product
}

// SessionReader owns one lease transaction for session validation, current
// permission resolution, and the authorized catalog read.
type SessionReader struct {
	lease    *keycustody.StoreLease
	sessions *authentication.Service
}

func NewSessionReader(lease *keycustody.StoreLease, sessions *authentication.Service) (*SessionReader, error) {
	if lease == nil || sessions == nil {
		return nil, ErrInvalidService
	}
	return &SessionReader{lease: lease, sessions: sessions}, nil
}

func (reader *SessionReader) Read(ctx context.Context, token authentication.SessionToken) (SessionCatalog, error) {
	if reader == nil || reader.lease == nil || reader.sessions == nil || ctx == nil {
		return SessionCatalog{}, ErrInvalidService
	}
	var result SessionCatalog
	err := reader.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := reader.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, reader.lease, nil)
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogRead)
		if !decision.Allowed {
			return ErrForbidden
		}
		categories, err := catalog.ListCategories(ctx, tx, false)
		if err != nil {
			return err
		}
		products, err := catalog.ListProducts(ctx, tx, false)
		if err != nil {
			return err
		}
		result = SessionCatalog{Categories: categories, Products: products}
		return nil
	})
	if err != nil {
		return SessionCatalog{}, err
	}
	return result, nil
}
