package httpapi

import (
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
)

func TestRestrictSessionPolicy(t *testing.T) {
	maximum := authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute, ShiftScope: "server-scope"}
	cases := []struct {
		name, payload  string
		valid          bool
		absolute, idle time.Duration
	}{
		{"omitted", "", true, 8 * time.Hour, 30 * time.Minute},
		{"shorter", `{"absolute_seconds":3600,"inactivity_seconds":300}`, true, time.Hour, 5 * time.Minute},
		{"equal maximum", `{"absolute_seconds":28800,"inactivity_seconds":1800}`, true, 8 * time.Hour, 30 * time.Minute},
		{"null", `null`, false, 0, 0},
		{"empty", `{}`, false, 0, 0},
		{"missing idle", `{"absolute_seconds":3600}`, false, 0, 0},
		{"zero", `{"absolute_seconds":3600,"inactivity_seconds":0}`, false, 0, 0},
		{"negative", `{"absolute_seconds":-1,"inactivity_seconds":1}`, false, 0, 0},
		{"fractional", `{"absolute_seconds":3600.5,"inactivity_seconds":300}`, false, 0, 0},
		{"over absolute", `{"absolute_seconds":28801,"inactivity_seconds":300}`, false, 0, 0},
		{"over idle", `{"absolute_seconds":28800,"inactivity_seconds":1801}`, false, 0, 0},
		{"idle exceeds absolute", `{"absolute_seconds":60,"inactivity_seconds":61}`, false, 0, 0},
		{"huge", `{"absolute_seconds":9223372036854775807,"inactivity_seconds":1}`, false, 0, 0},
		{"shift injection", `{"absolute_seconds":3600,"inactivity_seconds":300,"shift_scope":"forged"}`, false, 0, 0},
		{"trailing object", `{"absolute_seconds":3600,"inactivity_seconds":300}{}`, false, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, valid := restrictSessionPolicy(maximum, []byte(c.payload))
			if valid != c.valid {
				t.Fatalf("valid = %v, want %v", valid, c.valid)
			}
			if valid && (got.AbsoluteLifetime != c.absolute || got.InactivityLifetime != c.idle || got.ShiftScope != maximum.ShiftScope) {
				t.Fatalf("policy = %+v", got)
			}
		})
	}
}
