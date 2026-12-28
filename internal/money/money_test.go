package money

import (
	"errors"
	"testing"
)

func TestParseDecimalUsesExactMinorUnits(t *testing.T) {
	currency, err := NewCurrency("MXN", 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		decimal string
		minor   int64
	}{
		{decimal: "225.00", minor: 22500},
		{decimal: "19.99", minor: 1999},
		{decimal: "30.50", minor: 3050},
		{decimal: "0.00", minor: 0},
		{decimal: "19.9", minor: 1990},
		{decimal: "-0.01", minor: -1},
	} {
		t.Run(test.decimal, func(t *testing.T) {
			amount, err := ParseDecimal(currency, test.decimal)
			if err != nil {
				t.Fatalf("parse %q: %v", test.decimal, err)
			}
			if amount.MinorUnits() != test.minor || amount.Currency() != currency {
				t.Fatalf("parsed %q as %+v, want %d minor units in %s/%d", test.decimal, amount, test.minor, currency.Code(), currency.Scale())
			}
		})
	}
}

func TestCurrencyAndDecimalValidation(t *testing.T) {
	for _, test := range []struct {
		code  string
		scale uint8
	}{
		{code: "", scale: 2},
		{code: "mxn", scale: 2},
		{code: "M1N", scale: 2},
		{code: "US", scale: 2},
		{code: "MXN", scale: 19},
	} {
		if _, err := NewCurrency(test.code, test.scale); !errors.Is(err, ErrInvalidCurrency) {
			t.Errorf("NewCurrency(%q, %d) error = %v; want ErrInvalidCurrency", test.code, test.scale, err)
		}
	}
	currency, err := NewCurrency("MXN", 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", "1.001", "1.", ".5", "1e2", " 1.00", "1.00 ", "--1", "1..0", "92233720368547758.08", "-92233720368547758.09"} {
		if _, err := ParseDecimal(currency, value); !errors.Is(err, ErrInvalidAmount) {
			t.Errorf("ParseDecimal(%q) error = %v; want ErrInvalidAmount", value, err)
		}
	}
	if _, err := ParseDecimal(Currency{}, "1.00"); !errors.Is(err, ErrInvalidCurrency) {
		t.Fatalf("zero currency error = %v; want ErrInvalidCurrency", err)
	}
}

func TestDecimalIntegerBoundariesAndOverflow(t *testing.T) {
	unitCurrency, err := NewCurrency("USD", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		value string
		want  int64
	}{
		{value: "9223372036854775807", want: int64(1<<63 - 1)},
		{value: "-9223372036854775808", want: -1 << 63},
	} {
		amount, err := ParseDecimal(unitCurrency, test.value)
		if err != nil || amount.MinorUnits() != test.want {
			t.Errorf("ParseDecimal(%q) = %d, %v; want %d", test.value, amount.MinorUnits(), err, test.want)
		}
	}
	centCurrency, err := NewCurrency("MXN", 2)
	if err != nil {
		t.Fatal(err)
	}
	amount, err := ParseDecimal(centCurrency, "92233720368547758.07")
	if err != nil || amount.MinorUnits() != int64(1<<63-1) {
		t.Fatalf("maximum scaled amount = %d, %v", amount.MinorUnits(), err)
	}
}
