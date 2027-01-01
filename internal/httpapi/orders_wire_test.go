package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/orderservice"
)

func TestOrdersWireEmptyLinesAndExactIntegers(t *testing.T) {
	const exact int64 = 9007199254740993
	source := []orderservice.AccountView{
		{Account: orderservice.Account{Version: exact}},
		{Account: orderservice.Account{Version: exact}, Lines: []orderservice.DraftLine{{Version: exact, ProductVersion: exact, Quantity: exact}}},
	}
	result, err := ordersWire(map[string]any{"accounts": source, "tables": []orderservice.DiningTable(nil)})
	if err != nil {
		t.Fatal(err)
	}
	wire := result.(map[string]any)
	rows := wire["accounts"].([]any)
	empty := rows[0].(map[string]any)["draft_lines"]
	line := rows[1].(map[string]any)["draft_lines"].([]any)[0].(map[string]any)
	account := rows[0].(map[string]any)["account"].(map[string]any)
	if _, ok := empty.([]any); !ok {
		t.Fatalf("empty lines: %T", empty)
	}
	if _, ok := wire["tables"].([]any); !ok {
		t.Fatalf("empty tables: %T", wire["tables"])
	}
	for _, key := range []string{"version", "product_version", "quantity"} {
		if line[key] != "9007199254740993" {
			t.Fatalf("%s changed: %v (%T)", key, line[key], line[key])
		}
	}
	if account["version"] != "9007199254740993" {
		t.Fatalf("account version changed: %v", account["version"])
	}
	legacy := json.RawMessage(`{"account_version":9007199254740993,"line":{"quantity":9007199254740993,"line_total_minor":0}}`)
	recovered, err := ordersWire(orderservice.ReconciliationResult{Confirmed: true, Result: legacy})
	if err != nil {
		t.Fatal(err)
	}
	r := recovered.(map[string]any)["result"].(map[string]any)
	if r["account_version"] != "9007199254740993" || r["line"].(map[string]any)["quantity"] != "9007199254740993" || r["line"].(map[string]any)["line_total_minor"] != "0" {
		t.Fatalf("recovered value changed: %#v", r)
	}
	if string(legacy) != `{"account_version":9007199254740993,"line":{"quantity":9007199254740993,"line_total_minor":0}}` {
		t.Fatal("durable raw result mutated")
	}
}

func TestPreparationTaskWireProjectionOmitsFinancialAndIdentityFields(t *testing.T) {
	result := orderservice.MutationResult{
		AccountID: "00000000000000000000000000000001", TotalMinor: 975,
		CurrencyCode: "MXN", CurrencyScale: 2,
		PreparationTask: &orderservice.PreparationTask{
			ID: "00000000000000000000000000000002", StationCode: "kitchen", StepCode: "cook",
			State: "prepared", Version: 9007199254740993, CreatedBy: "00000000000000000000000000000003",
		},
	}
	projection, err := preparationTaskResult(result)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	if projection.Version != "9007199254740993" {
		t.Fatalf("version lost precision: %q", projection.Version)
	}
	for _, forbidden := range []string{"total_minor", "currency_code", "account_id", "created_by", "updated_by", "MXN", "975"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("preparation response leaks %q: %s", forbidden, encoded)
		}
	}
}
