package catalog

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
)

const idSize = 16

var ErrInvalidID = errors.New("catalog identifier is invalid")

type ID string

func NewID() (ID, error) {
	var value [idSize]byte
	for {
		if _, err := io.ReadFull(rand.Reader, value[:]); err != nil {
			return "", err
		}
		var combined byte
		for _, part := range value {
			combined |= part
		}
		if combined != 0 {
			return ID(hex.EncodeToString(value[:])), nil
		}
	}
}

func ParseID(value string) (ID, error) {
	if len(value) != idSize*2 {
		return "", ErrInvalidID
	}
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != idSize || value != stringLowerHex(value) {
		return "", ErrInvalidID
	}
	return ID(value), nil
}

func (id ID) Valid() bool {
	_, err := ParseID(string(id))
	return err == nil
}

func (id ID) String() string {
	return string(id)
}

func stringLowerHex(value string) string {
	for index := 0; index < len(value); index++ {
		if value[index] >= 'A' && value[index] <= 'F' {
			return ""
		}
	}
	return value
}
