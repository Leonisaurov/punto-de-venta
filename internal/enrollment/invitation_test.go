package enrollment

import (
	"bytes"
	"encoding/base64"
	"encoding/gob"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const installation = "00000000000000000000000000000001"
const foreign = "00000000000000000000000000000002"
const enrollmentA = "00000000000000000000000000000003"
const enrollmentB = "00000000000000000000000000000004"

var a = Binding{installation, enrollmentA}
var b = Binding{installation, enrollmentB}

func fixture(t *testing.T, capacity int) (*Invitations, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	s, err := New(installation, capacity, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, &now
}

func issue(t *testing.T, s *Invitations, binding Binding, lifetime time.Duration) Secret {
	t.Helper()
	secret, err := s.Issue(binding, lifetime)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func requireError(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v; want %v", err, want)
	}
}

func TestInvitationScopeAndSingleUse(t *testing.T) {
	s, _ := fixture(t, 2)
	token := issue(t, s, a, time.Minute)
	other := issue(t, s, b, time.Minute)
	if token == other {
		t.Fatal("duplicate random secret")
	}
	if raw, err := base64.RawURLEncoding.Strict().DecodeString(token.wire); err != nil || len(raw) != 32 {
		t.Fatal("invalid secret format")
	}
	digest, ok := secretDigest(token)
	if !ok || s.records[digest].enrollmentID != enrollmentA {
		t.Fatal("digest-only record missing")
	}
	if strings.Contains(fmt.Sprintf("%v %#v %s", token, token, token), token.wire) {
		t.Fatal("secret in ordinary formatting")
	}
	requireError(t, s.Consume(Binding{foreign, enrollmentA}, token), ErrRejected)
	requireError(t, s.Consume(b, token), ErrRejected)
	requireError(t, s.Revoke(Binding{foreign, enrollmentA}), ErrRejected)
	requireError(t, s.Consume(a, other), ErrRejected)
	for _, malformed := range []Secret{{}, {wire: strings.Repeat("A", 42)}, {wire: token.wire + "="}, {wire: strings.Repeat("!", 43)}, {wire: strings.Repeat("A", 42) + "B"}} {
		requireError(t, s.Consume(a, malformed), ErrRejected)
	}
	if err := s.Consume(a, token); err != nil {
		t.Fatal(err)
	}
	requireError(t, s.Consume(a, token), ErrRejected)
	if err := s.Consume(b, other); err != nil {
		t.Fatal(err)
	}
}

func TestInvitationPreviewIsNonConsumingAndScoped(t *testing.T) {
	s, _ := fixture(t, 4)
	token := issue(t, s, a, time.Minute)
	for i := 0; i < 3; i++ {
		if err := s.Preview(a, token); err != nil {
			t.Fatalf("preview %d: %v", i, err)
		}
	}
	requireError(t, s.Preview(b, token), ErrRejected)
	requireError(t, s.Preview(Binding{foreign, enrollmentA}, token), ErrRejected)
	if err := s.Consume(a, token); err != nil {
		t.Fatalf("consume after non-consuming previews: %v", err)
	}
	requireError(t, s.Preview(a, token), ErrRejected)
}

func TestInvitationPreviewFailsClosedForExpiryRevokeRestartAndRollback(t *testing.T) {
	s, now := fixture(t, 4)
	expiring := issue(t, s, a, time.Minute)
	*now = now.Add(time.Minute)
	requireError(t, s.Preview(a, expiring), ErrRejected)
	*now = now.Add(time.Second)
	revoked := issue(t, s, a, time.Minute)
	if err := s.Revoke(a); err != nil {
		t.Fatal(err)
	}
	requireError(t, s.Preview(a, revoked), ErrRejected)
	*now = now.Add(time.Second)
	closed := issue(t, s, a, time.Minute)
	s.Close()
	requireError(t, s.Preview(a, closed), ErrRejected)

	rollbackNow := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	rollback, err := New(installation, 2, func() time.Time { return rollbackNow })
	if err != nil {
		t.Fatal(err)
	}
	defer rollback.Close()
	rollbackToken := issue(t, rollback, a, time.Minute)
	rollbackNow = rollbackNow.Add(-time.Second)
	requireError(t, rollback.Preview(a, rollbackToken), ErrRejected)
	rollbackNow = rollbackNow.Add(2 * time.Second)
	requireError(t, rollback.Preview(a, rollbackToken), ErrRejected)
}

func TestInvitationCapacityExpiryAndRevocation(t *testing.T) {
	s, now := fixture(t, 2)
	token := issue(t, s, a, time.Minute)
	_, err := s.Issue(a, time.Minute)
	requireError(t, err, ErrCapacity)
	other := issue(t, s, b, 2*time.Minute)
	c := Binding{installation, "00000000000000000000000000000005"}
	_, err = s.Issue(c, time.Minute)
	requireError(t, err, ErrCapacity)
	*now = now.Add(time.Minute)
	requireError(t, s.Consume(a, token), ErrRejected)
	newToken := issue(t, s, a, time.Minute)
	if err := s.Revoke(a); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(a); err != nil {
		t.Fatal(err)
	}
	requireError(t, s.Consume(a, newToken), ErrRejected)
	if err := s.Consume(b, other); err != nil {
		t.Fatal(err)
	}
	third := issue(t, s, c, time.Minute)
	s.Close()
	requireError(t, s.Consume(c, third), ErrRejected)
	_, err = s.Issue(a, time.Minute)
	requireError(t, err, ErrUnavailable)
}

func TestInvitationClockRollbackCloses(t *testing.T) {
	s, now := fixture(t, 1)
	token := issue(t, s, a, time.Minute)
	*now = now.Add(-time.Second)
	requireError(t, s.Consume(a, token), ErrRejected)
	*now = now.Add(time.Second)
	_, err := s.Issue(a, time.Minute)
	requireError(t, err, ErrUnavailable)
	requireError(t, s.Consume(a, token), ErrRejected)
}

func TestInvitationConcurrentConsume(t *testing.T) {
	s, _ := fixture(t, 1)
	token := issue(t, s, a, time.Minute)
	var successes atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := s.Consume(a, token); err == nil {
				successes.Add(1)
			} else if !errors.Is(err, ErrRejected) {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("successful consumes: %d; want one", successes.Load())
	}
}

func TestInvitationInvalidConfigurationAndBounds(t *testing.T) {
	for _, id := range []string{"", strings.Repeat("0", 32), strings.Repeat("G", 32), "192.0.2.1"} {
		_, err := New(id, 1, time.Now)
		requireError(t, err, ErrConfiguration)
	}
	for _, capacity := range []int{0, -1, 129} {
		_, err := New(installation, capacity, time.Now)
		requireError(t, err, ErrConfiguration)
	}
	_, err := New(installation, 1, nil)
	requireError(t, err, ErrConfiguration)
	s, _ := fixture(t, 1)
	for _, ttl := range []time.Duration{0, -1, 15*time.Minute + 1} {
		_, err := s.Issue(a, ttl)
		requireError(t, err, ErrRejected)
	}
	for _, binding := range []Binding{{foreign, enrollmentA}, {installation, installation[:31]}, {installation, strings.Repeat("0", 32)}} {
		_, err := s.Issue(binding, time.Minute)
		requireError(t, err, ErrRejected)
	}
	_ = issue(t, s, a, 15*time.Minute)
}

func TestInvitationRestartAndZeroClock(t *testing.T) {
	s, _ := fixture(t, 1)
	token := issue(t, s, a, time.Minute)
	fresh, _ := fixture(t, 1)
	requireError(t, fresh.Consume(a, token), ErrRejected)
	zero, err := New(installation, 1, func() time.Time { return time.Time{} })
	if err != nil {
		t.Fatal(err)
	}
	_, err = zero.Issue(a, time.Minute)
	requireError(t, err, ErrUnavailable)
	var uninitialized Invitations
	_, err = uninitialized.Issue(a, time.Minute)
	requireError(t, err, ErrRejected)
}

func TestInvitationConcurrentIssueAndRevoke(t *testing.T) {
	s, _ := fixture(t, 4)
	var leaders atomic.Int32
	var wg sync.WaitGroup
	var token Secret
	var tokenMu sync.Mutex
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.Issue(a, time.Minute)
			if err == nil {
				leaders.Add(1)
				tokenMu.Lock()
				token = got
				tokenMu.Unlock()
			} else if !errors.Is(err, ErrCapacity) {
				t.Errorf("unexpected issue error: %v", err)
			}
		}()
	}
	wg.Wait()
	if leaders.Load() != 1 {
		t.Fatalf("issued %d invitations for one intended enrollment", leaders.Load())
	}
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		if err := s.Revoke(a); err != nil {
			t.Errorf("revoke: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		if err := s.Consume(a, token); err != nil && !errors.Is(err, ErrRejected) {
			t.Errorf("consume: %v", err)
		}
	}()
	close(start)
	wg.Wait()
	requireError(t, s.Consume(a, token), ErrRejected)
	replacement := issue(t, s, a, time.Minute)
	requireError(t, s.Consume(a, token), ErrRejected)
	if err := s.Consume(a, replacement); err != nil {
		t.Fatal(err)
	}
}

func TestInvitationRejectsGenericJSONSerialization(t *testing.T) {
	s, _ := fixture(t, 1)
	token := issue(t, s, a, time.Minute)
	if _, err := json.Marshal(token); err == nil {
		t.Fatal("generic JSON serialization accepted a bearer invitation")
	}
}

func TestInvitationRejectsOtherGenericSerializationAndRedactsLogs(t *testing.T) {
	s, _ := fixture(t, 1)
	token := issue(t, s, a, time.Minute)
	type envelope struct{ Invitation Secret }
	nested := envelope{token}
	for _, value := range []any{token, nested, map[string]Secret{"test": token}, map[Secret]string{token: "test"}} {
		encoded, err := json.Marshal(value)
		if !errors.Is(err, ErrSecretSerialization) || bytes.Contains(encoded, []byte(token.wire)) || strings.Contains(fmt.Sprint(err), token.wire) {
			t.Fatal("generic JSON serialization did not reject safely")
		}
	}
	if encoded, err := xml.Marshal(nested); !errors.Is(err, ErrSecretSerialization) || bytes.Contains(encoded, []byte(token.wire)) {
		t.Fatal("XML nested serialization did not reject safely")
	}
	var gobBytes bytes.Buffer
	if err := gob.NewEncoder(&gobBytes).Encode(nested); !errors.Is(err, ErrSecretSerialization) || bytes.Contains(gobBytes.Bytes(), []byte(token.wire)) {
		t.Fatal("gob serialization did not reject safely")
	}
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("synthetic fixture", "invitation", token)
	if !strings.Contains(log.String(), redactedSecret) || strings.Contains(log.String(), token.wire) {
		t.Fatal("structured log did not redact invitation")
	}
	if formatted := fmt.Sprintf("%v %+v %#v %s %q %x", token, token, token, token, token, token); strings.Contains(formatted, token.wire) || strings.Contains(formatted, fmt.Sprintf("%x", token.wire)) {
		t.Fatal("formatted output includes bearer invitation")
	}
	var decoded Secret
	if err := json.Unmarshal([]byte(`"not-an-invitation"`), &decoded); !errors.Is(err, ErrSecretSerialization) {
		t.Fatal("generic JSON deserialization accepted invitation")
	}
	requireError(t, s.Consume(a, decoded), ErrRejected)
	if err := s.Consume(a, token); err != nil {
		t.Fatal(err)
	}
}
