package catalog

import (
	"errors"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/money"
)

func TestValidateBasePriceRequiresValidNonnegativeMoney(t *testing.T) {
	currency, err := money.NewCurrency("MXN", 2)
	if err != nil {
		t.Fatal(err)
	}
	zero, err := money.New(0, currency)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateBasePrice(zero); err != nil {
		t.Fatalf("zero-price product rejected: %v", err)
	}
	negative, err := money.New(-1, currency)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateBasePrice(negative); !errors.Is(err, ErrInvalidBasePrice) {
		t.Fatalf("negative base price error = %v; want ErrInvalidBasePrice", err)
	}
	if err := ValidateBasePrice(money.Money{}); !errors.Is(err, ErrInvalidBasePrice) {
		t.Fatalf("zero-value monetary amount error = %v; want ErrInvalidBasePrice", err)
	}
}
