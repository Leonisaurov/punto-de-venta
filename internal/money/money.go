package money

import (
	"errors"
	"strconv"
	"strings"
)

const (
	maxScale         = 18
	maxDecimalLength = 40
)

var (
	ErrInvalidCurrency = errors.New("currency code or scale is invalid")
	ErrInvalidAmount   = errors.New("decimal amount is invalid or out of range")
)

// Currency explicitly defines the code and decimal scale used by an amount.
type Currency struct {
	code  string
	scale uint8
}

func NewCurrency(code string, scale uint8) (Currency, error) {
	if len(code) != 3 || scale > maxScale {
		return Currency{}, ErrInvalidCurrency
	}
	for index := 0; index < len(code); index++ {
		if code[index] < 'A' || code[index] > 'Z' {
			return Currency{}, ErrInvalidCurrency
		}
	}
	return Currency{code: code, scale: scale}, nil
}

func (currency Currency) Code() string {
	return currency.code
}

func (currency Currency) Scale() uint8 {
	return currency.scale
}

func (currency Currency) valid() bool {
	if len(currency.code) != 3 || currency.scale > maxScale {
		return false
	}
	for index := 0; index < len(currency.code); index++ {
		if currency.code[index] < 'A' || currency.code[index] > 'Z' {
			return false
		}
	}
	return true
}

// Money stores authoritative signed integer minor units with an explicit unit.
type Money struct {
	minorUnits int64
	currency   Currency
}

func New(minorUnits int64, currency Currency) (Money, error) {
	if !currency.valid() {
		return Money{}, ErrInvalidCurrency
	}
	return Money{minorUnits: minorUnits, currency: currency}, nil
}

// ParseDecimal converts a decimal string exactly; it never rounds or uses
// binary floating-point arithmetic.
func ParseDecimal(currency Currency, value string) (Money, error) {
	if !currency.valid() {
		return Money{}, ErrInvalidCurrency
	}
	if len(value) == 0 || len(value) > maxDecimalLength || strings.TrimSpace(value) != value {
		return Money{}, ErrInvalidAmount
	}

	negative := false
	if value[0] == '-' || value[0] == '+' {
		negative = value[0] == '-'
		value = value[1:]
	}
	if value == "" || strings.Count(value, ".") > 1 {
		return Money{}, ErrInvalidAmount
	}
	whole, fraction, hasFraction := strings.Cut(value, ".")
	if whole == "" || (hasFraction && fraction == "") || len(fraction) > int(currency.scale) {
		return Money{}, ErrInvalidAmount
	}
	if !asciiDigits(whole) || (hasFraction && !asciiDigits(fraction)) {
		return Money{}, ErrInvalidAmount
	}
	fraction += strings.Repeat("0", int(currency.scale)-len(fraction))
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return Money{currency: currency}, nil
	}
	if negative {
		digits = "-" + digits
	}
	minorUnits, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return Money{}, ErrInvalidAmount
	}
	return Money{minorUnits: minorUnits, currency: currency}, nil
}

func (amount Money) MinorUnits() int64 {
	return amount.minorUnits
}

func (amount Money) Currency() Currency {
	return amount.currency
}

func (amount Money) Valid() bool {
	return amount.currency.valid()
}

func asciiDigits(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}
