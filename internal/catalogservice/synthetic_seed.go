package catalogservice

import (
	"context"
	"database/sql"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
)

type syntheticCatalogSeedSnapshot struct {
	Version    int64              `json:"version"`
	Origin     string             `json:"origin"`
	Categories []catalog.Category `json:"categories"`
	Products   []productSnapshot  `json:"products"`
}

// SeedSyntheticCatalog provisions only the fixed fictitious catalog used by
// attended setup. It requires the current installation owner and an explicit
// persisted catalog.read role grant; it is not a business mutation API.
func SeedSyntheticCatalog(ctx context.Context, lease *keycustody.StoreLease, actorRef identity.ActorID) error {
	if ctx == nil || lease == nil || actorRef == "" {
		return ErrInvalidService
	}
	installationValue, err := lease.InstallationID()
	if err != nil {
		return err
	}
	installationID, err := catalog.ParseID(installationValue)
	if err != nil {
		return ErrInvalidActor
	}
	actorID, err := catalog.ParseID(actorRef.String())
	if err != nil {
		return ErrInvalidActor
	}
	categories, products, err := syntheticSeedData()
	if err != nil {
		return err
	}
	occurredAt := time.Now().UTC().Format(time.RFC3339Nano)
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, actorRef, lease, nil)
		if err != nil {
			return err
		}
		if !principal.OwnerAuthority() || string(principal.UserID()) != actorRef.String() {
			return ErrForbidden
		}
		var grants int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM role_permission_grants WHERE role_id = ? AND permission_id = ?`, string(principal.RoleID()), string(authorization.PermissionCatalogRead)).Scan(&grants); err != nil {
			return storageError(ctx)
		}
		if grants != 1 || !authorization.Evaluate(policy, &principal, authorization.PermissionCatalogRead).Allowed {
			return ErrForbidden
		}
		var existingCategories, existingProducts int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM categories`).Scan(&existingCategories); err != nil {
			return storageError(ctx)
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM products`).Scan(&existingProducts); err != nil {
			return storageError(ctx)
		}
		if existingCategories != 0 || existingProducts != 0 {
			return ErrInvalidState
		}
		for _, category := range categories {
			if err := catalog.InsertCategory(ctx, tx, category); err != nil {
				return err
			}
		}
		for _, product := range products {
			if err := catalog.InsertProduct(ctx, tx, product); err != nil {
				return err
			}
		}
		productSnapshots := make([]productSnapshot, len(products))
		for index, product := range products {
			productSnapshots[index] = snapshotProduct(product)
		}
		details := changeDetails{Result: syntheticCatalogSeedSnapshot{
			Version: 1, Origin: "attended_local_setup", Categories: categories, Products: productSnapshots,
		}}
		return writeMutationRecords(ctx, tx, actorID, "installation", installationID, "installation.synthetic.catalog_seeded", occurredAt, details)
	})
}

func syntheticSeedData() ([]catalog.Category, []catalog.Product, error) {
	categories := make([]catalog.Category, 2)
	categoryNames := []string{"Bebidas", "Panadería"}
	for index := range categories {
		id, err := catalog.NewID()
		if err != nil {
			return nil, nil, ErrIdentifierGeneration
		}
		categories[index] = catalog.Category{ID: id, Name: categoryNames[index], IsActive: true, Version: 1}
	}
	currency, err := money.NewCurrency("MXN", 2)
	if err != nil {
		return nil, nil, ErrInvalidPrice
	}
	type productSeed struct {
		name       string
		categoryID catalog.ID
		price      string
	}
	inputs := []productSeed{
		{name: "Agua de jamaica", categoryID: categories[0].ID, price: "47.50"},
		{name: "Café de olla", categoryID: categories[0].ID, price: "42.00"},
		{name: "Concha", categoryID: categories[1].ID, price: "26.00"},
	}
	products := make([]catalog.Product, len(inputs))
	for index, input := range inputs {
		id, err := catalog.NewID()
		if err != nil {
			return nil, nil, ErrIdentifierGeneration
		}
		price, err := money.ParseDecimal(currency, input.price)
		if err != nil {
			return nil, nil, ErrInvalidPrice
		}
		products[index] = catalog.Product{
			ID: id, Name: input.name, CategoryID: input.categoryID,
			BasePrice: price, IsActive: true, Version: 1,
		}
	}
	return categories, products, nil
}
