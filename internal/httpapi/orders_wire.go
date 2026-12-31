package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
)

// Orders wire data uses decimal strings for potentially 64-bit quantities,
// monetary amounts, and version fields, just as the catalog API does. The
// durable snapshots and idempotency hashes must not be changed to achieve that.
// json.Number retains the exact lexical integer before browser parsing.
func ordersWire(value any) (any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	normalizeOrderWire(decoded)
	return decoded, nil
}

func normalizeOrderWire(value any) {
	switch data := value.(type) {
	case map[string]any:
		for key, item := range data {
			switch key {
			case "version", "account_version", "product_version", "quantity",
				"total_minor", "unit_price_minor", "line_total_minor", "price_delta_minor",
				"on_hand_units", "reserved_units":
				if number, ok := item.(json.Number); ok {
					data[key] = number.String()
				}
			case "accounts", "tables", "draft_lines", "applied_options":
				if item == nil {
					data[key] = []any{}
				}
			}
			normalizeOrderWire(data[key])
		}
	case []any:
		for _, item := range data {
			normalizeOrderWire(item)
		}
	}
}

func writeOrdersJSON(w http.ResponseWriter, value any) {
	result, err := ordersWire(value)
	if err != nil {
		http.Error(w, "No se pudo cargar la operación.", http.StatusServiceUnavailable)
		return
	}
	writeSyntheticJSON(w, http.StatusOK, result)
}
