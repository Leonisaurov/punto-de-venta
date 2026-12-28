package catalog

import (
	"errors"

	"github.com/Leonisaurov/punto-de-venta/internal/money"
)

var ErrInvalidBasePrice = errors.New("catalog base price must be valid and nonnegative")

func ValidateBasePrice(price money.Money) error {
	if !price.Valid() || price.MinorUnits() < 0 {
		return ErrInvalidBasePrice
	}
	return nil
}
