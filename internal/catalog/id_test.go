package catalog

import (
	"errors"
	"testing"
)

func TestNewIDCreatesOpaqueStableFormat(t *testing.T) {
	seen := make(map[ID]struct{}, 100)
	for range 100 {
		id, err := NewID()
		if err != nil {
			t.Fatalf("generate catalog identifier: %v", err)
		}
		if !id.Valid() || len(id.String()) != 32 {
			t.Fatalf("generated identifier %q is not 32 lowercase hex characters", id)
		}
		if _, exists := seen[id]; exists {
			t.Fatalf("generated duplicate identifier %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestParseIDRejectsInvalidRepresentations(t *testing.T) {
	valid := "0123456789abcdef0123456789abcdef"
	id, err := ParseID(valid)
	if err != nil || id.String() != valid {
		t.Fatalf("ParseID(%q) = %q, %v", valid, id, err)
	}
	for _, value := range []string{"", "0123", "0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef0123456789abcdeg"} {
		if _, err := ParseID(value); !errors.Is(err, ErrInvalidID) {
			t.Errorf("ParseID(%q) error = %v; want ErrInvalidID", value, err)
		}
	}
}
