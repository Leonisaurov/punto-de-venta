package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

func TestSyntheticApplicationSetupHTTPSLoginCatalogAndLogout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	executable := filepath.Join(t.TempDir(), "punto-de-venta")
	if err := os.WriteFile(executable, []byte("synthetic test executable"), 0o600); err != nil {
		t.Fatalf("create synthetic executable path: %v", err)
	}
	application, err := Compose(Config{
		Mode: ModeSynthetic, ListenAddress: "127.0.0.1:0", Version: "synthetic-test", ExecutablePath: executable,
	})
	if err != nil {
		t.Fatalf("compose explicit synthetic HTTPS mode: %v", err)
	}
	setup := SyntheticSetup{StoragePassphrase: "synthetic storage unlock passphrase", ActorPassword: "synthetic owner password 47"}
	if _, err := application.InitializeSynthetic(ctx, setup); !errors.Is(err, ErrInitializationConfirmationRequired) {
		t.Fatalf("setup without initialization confirmation = %v", err)
	}
	setup.ConfirmInitialization = true
	if _, err := application.InitializeSynthetic(ctx, setup); !errors.Is(err, ErrOwnerEnrollmentConfirmationRequired) {
		t.Fatalf("setup without owner-enrollment confirmation = %v", err)
	}
	if application.vault != nil || application.syntheticRoot != "" {
		t.Fatal("an unconfirmed setup created persistent state")
	}
	setup.ConfirmOwnerEnrollment = func(info SyntheticInfo) (bool, error) {
		if info.ActorID == "" || info.CredentialID == "" {
			return false, errors.New("owner confirmation did not identify the selected synthetic actor")
		}
		return true, nil
	}
	info, err := application.InitializeSynthetic(ctx, setup)
	if err != nil {
		t.Fatalf("initialize and enroll synthetic installation: %v", err)
	}
	if info.ActorID == "" || info.CredentialID == "" || !strings.HasPrefix(info.RootFingerprint, "SHA256:") || strings.Count(info.RootFingerprint, ":") != 32 || info.RootCertificatePath == "" {
		t.Fatalf("synthetic setup summary is incomplete: %+v", info)
	}
	if err := ValidateSyntheticSeparation(application.paths.DataDirectory, application.syntheticRoot); err != nil {
		t.Fatalf("synthetic installation overlaps persistent application data: %v", err)
	}
	if _, err := os.Stat(application.paths.DataDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("synthetic setup created persistent data directory: %v", err)
	}
	rootPEM, err := os.ReadFile(info.RootCertificatePath)
	if err != nil {
		t.Fatalf("read explicitly exported public root: %v", err)
	}
	if bytes.Contains(rootPEM, []byte("PRIVATE KEY")) {
		t.Fatal("public root export contains private key material")
	}
	if err := assertSyntheticSecretsAbsent(application.syntheticRoot, setup.StoragePassphrase, setup.ActorPassword); err != nil {
		t.Fatalf("synthetic secret appeared in a persisted artifact: %v", err)
	}
	if err := application.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			actorID, err := identity.ParseActorID(info.ActorID)
			if err != nil {
				return err
			}
			principal, policy, err := identity.ResolveForInstallation(ctx, tx, actorID, lease, nil)
			if err != nil {
				return err
			}
			if !principal.OwnerAuthority() || !authorization.Evaluate(policy, &principal, authorization.PermissionCatalogRead).Allowed {
				return errors.New("synthetic owner binding or explicit catalog.read grant was not resolved")
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id = ? AND permission_id = ?`, string(principal.RoleID()), string(authorization.PermissionCatalogRead))
			if err != nil {
				return err
			}
			principal, policy, err = identity.ResolveForInstallation(ctx, tx, actorID, lease, nil)
			if err != nil {
				return err
			}
			if authorization.Evaluate(policy, &principal, authorization.PermissionCatalogRead).Allowed {
				return errors.New("owner authority implicitly granted catalog.read")
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, string(principal.RoleID()), string(authorization.PermissionCatalogRead))
			return err
		})
	}); err != nil {
		t.Fatalf("verify explicit permission grant and owner non-escalation: %v", err)
	}

	ready := make(chan SyntheticInfo, 1)
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- application.RunWithReady(ctx, func(info SyntheticInfo) error {
			ready <- info
			return nil
		})
	}()
	var running SyntheticInfo
	select {
	case running = <-ready:
	case err := <-serveResult:
		t.Fatalf("synthetic HTTPS server failed before readiness: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("synthetic HTTPS server did not become ready")
	}
	rootPool := x509.NewCertPool()
	if !rootPool.AppendCertsFromPEM(rootPEM) {
		t.Fatal("could not trust the explicitly exported synthetic root")
	}
	unknownRootClient := &http.Client{
		Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}},
		Timeout:   3 * time.Second,
	}
	if response, err := unknownRootClient.Get(running.URL); err == nil {
		_ = response.Body.Close()
		t.Fatal("client with no synthetic root trust accepted HTTPS")
	}
	wrongHostClient := &http.Client{
		Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: rootPool, ServerName: "wrong.synthetic.invalid", MinVersion: tls.VersionTLS12}},
		Timeout:   3 * time.Second,
	}
	if response, err := wrongHostClient.Get(running.URL); err == nil {
		_ = response.Body.Close()
		t.Fatal("trusted client accepted a certificate for the wrong hostname")
	}
	plainURL := strings.Replace(running.URL, "https://", "http://", 1) + "/api/login"
	plainClient := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 3 * time.Second}
	plainRequest, err := http.NewRequest(http.MethodPost, plainURL, nil)
	if err != nil {
		t.Fatal("construct plaintext authentication probe")
	}
	if response, err := plainClient.Do(plainRequest); err == nil {
		_ = response.Body.Close()
		if response.StatusCode < http.StatusBadRequest || len(response.Cookies()) != 0 {
			t.Fatalf("plaintext HTTP probe was not rejected before authentication: status=%d cookies=%d", response.StatusCode, len(response.Cookies()))
		}
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("create isolated cookie jar: %v", err)
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: rootPool, MinVersion: tls.VersionTLS12}},
		Jar:       jar,
		Timeout:   5 * time.Second,
	}
	homeResponse, homeBody := syntheticRequest(t, client, http.MethodGet, running.URL+"/", nil, "", "", "")
	if homeResponse.StatusCode != http.StatusOK || !bytes.Contains(homeBody, []byte("entorno sintético")) || homeResponse.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("synthetic application entry response status/headers/body = %d/%v/%s", homeResponse.StatusCode, homeResponse.Header, homeBody)
	}
	alternateEntry, _ := syntheticRequest(t, client, http.MethodGet, running.URL+"/synthetic.html", nil, "", "", "")
	if alternateEntry.StatusCode != http.StatusNotFound {
		t.Fatalf("synthetic application exposed its alternate HTML entry: %d", alternateEntry.StatusCode)
	}
	target, err := url.Parse(running.URL)
	if err != nil {
		t.Fatal(err)
	}
	response, body := syntheticRequest(t, client, http.MethodGet, running.URL+"/api/csrf", nil, "", "", "")
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("CSRF bootstrap status/cache-control = %d/%q", response.StatusCode, response.Header.Get("Cache-Control"))
	}
	var csrf struct {
		Token string `json:"csrf_token"`
	}
	if err := json.Unmarshal(body, &csrf); err != nil || csrf.Token == "" {
		t.Fatal("CSRF bootstrap response is invalid")
	}

	wrongHost, body := syntheticRequest(t, client, http.MethodGet, running.URL+"/api/csrf", nil, running.URL, "", "127.0.0.1.evil:"+target.Port())
	if wrongHost.StatusCode != http.StatusBadRequest && wrongHost.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("incorrect Host status = %d body=%s", wrongHost.StatusCode, body)
	}
	loginBody, err := json.Marshal(map[string]string{"credential_id": info.CredentialID, "password": "synthetic wrong password"})
	if err != nil {
		t.Fatal(err)
	}
	wrongPortOrigin := strings.TrimSuffix(running.URL, target.Port()) + "1"
	for _, test := range []struct {
		name   string
		origin string
		csrf   string
	}{
		{name: "missing origin", csrf: csrf.Token},
		{name: "foreign origin", origin: "https://attacker.invalid", csrf: csrf.Token},
		{name: "opaque null origin", origin: "null", csrf: csrf.Token},
		{name: "same host wrong port", origin: wrongPortOrigin, csrf: csrf.Token},
		{name: "missing csrf", origin: running.URL},
	} {
		t.Run(test.name, func(t *testing.T) {
			response, _ := syntheticRequest(t, client, http.MethodPost, running.URL+"/api/login", loginBody, test.origin, test.csrf, "")
			if response.StatusCode != http.StatusForbidden {
				t.Fatalf("untrusted login request status = %d; want 403", response.StatusCode)
			}
		})
	}
	response, body = syntheticRequest(t, client, http.MethodPost, running.URL+"/api/login", loginBody, running.URL, csrf.Token, "")
	if response.StatusCode != http.StatusUnauthorized || bytes.Contains(body, []byte("synthetic wrong password")) || len(response.Cookies()) != 0 {
		t.Fatalf("invalid credentials response contract failed: status=%d password_echo=%t cookie_count=%d", response.StatusCode, bytes.Contains(body, []byte("synthetic wrong password")), len(response.Cookies()))
	}
	loginBody, err = json.Marshal(map[string]string{"credential_id": info.CredentialID, "password": setup.ActorPassword})
	if err != nil {
		t.Fatal(err)
	}
	response, body = syntheticRequest(t, client, http.MethodPost, running.URL+"/api/login", loginBody, running.URL, csrf.Token, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("valid synthetic login status=%d", response.StatusCode)
	}
	var authenticatedSession struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(body, &authenticatedSession); err != nil || authenticatedSession.CSRFToken == "" {
		t.Fatal("authenticated login did not return its session-bound CSRF token")
	}
	cookies := response.Cookies()
	if len(cookies) != 1 || cookies[0].Name != "__Host-pvd_session" || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" || cookies[0].Domain != "" {
		t.Fatalf("session cookie attributes are invalid: count=%d", len(cookies))
	}
	if len(jar.Cookies(target)) != 1 || bytes.Contains(body, []byte(cookies[0].Value)) {
		t.Fatal("session token was not confined to the protected cookie")
	}
	if err := assertSyntheticSecretsAbsent(application.syntheticRoot, setup.StoragePassphrase, setup.ActorPassword, cookies[0].Value); err != nil {
		t.Fatalf("session or credential secret appeared in a persisted artifact: %v", err)
	}
	response, body = syntheticRequest(t, client, http.MethodGet, running.URL+"/api/session", nil, "", "", "")
	if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"authenticated":true`)) {
		t.Fatalf("authenticated session response status=%d authenticated_flag=%t", response.StatusCode, bytes.Contains(body, []byte(`"authenticated":true`)))
	}
	response, body = syntheticRequest(t, client, http.MethodGet, running.URL+"/api/catalog", nil, "", "", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized catalog status=%d", response.StatusCode)
	}
	var catalog struct {
		Categories []struct {
			Name string `json:"name"`
		} `json:"categories"`
		Products []struct {
			Name     string `json:"name"`
			Price    string `json:"price"`
			Currency string `json:"currency"`
		} `json:"products"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil || len(catalog.Categories) == 0 || len(catalog.Products) == 0 {
		t.Fatal("catalog response is invalid or empty")
	}
	foundExactPrice := false
	for _, product := range catalog.Products {
		if product.Name == "Agua de jamaica" && product.Price == "47.50" && product.Currency == "MXN" {
			foundExactPrice = true
		}
	}
	if !foundExactPrice {
		t.Fatalf("catalog did not return the exact persisted fictitious price: %+v", catalog.Products)
	}
	response, _ = syntheticRequest(t, client, http.MethodPost, running.URL+"/api/catalog/products", []byte(`{}`), running.URL, authenticatedSession.CSRFToken, "")
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("unauthorized catalog mutation route returned status %d", response.StatusCode)
	}
	t.Run("own sessions over trusted HTTPS", func(t *testing.T) {
		otherJar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		otherClient := &http.Client{Transport: client.Transport, Jar: otherJar, Timeout: 5 * time.Second}
		response, payload := syntheticRequest(t, otherClient, http.MethodGet, running.URL+"/api/sessions", nil, "", "", "")
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated list: %d", response.StatusCode)
		}
		response, payload = syntheticRequest(t, otherClient, http.MethodPost, running.URL+"/api/login", loginBody, running.URL, csrf.Token, "")
		var otherSession struct {
			CSRFToken string `json:"csrf_token"`
		}
		if response.StatusCode != http.StatusOK || json.Unmarshal(payload, &otherSession) != nil || otherSession.CSRFToken == "" {
			t.Fatal("failed second synthetic login")
		}
		type sessionView struct {
			ID      string `json:"id"`
			Current bool   `json:"current"`
		}
		var inventory struct {
			Sessions []sessionView `json:"sessions"`
		}
		response, payload = syntheticRequest(t, client, http.MethodGet, running.URL+"/api/sessions", nil, "", authenticatedSession.CSRFToken, "")
		if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" || json.Unmarshal(payload, &inventory) != nil || len(inventory.Sessions) != 2 || !inventory.Sessions[0].Current || inventory.Sessions[1].Current {
			t.Fatalf("invalid HTTPS session inventory status=%d", response.StatusCode)
		}
		for _, jar := range []*cookiejar.Jar{jar, otherJar} {
			for _, cookie := range jar.Cookies(target) {
				if bytes.Contains(payload, []byte(cookie.Value)) {
					t.Fatal("bearer exposed in inventory")
				}
			}
		}
		if bytes.Contains(payload, []byte(authenticatedSession.CSRFToken)) || bytes.Contains(payload, []byte(otherSession.CSRFToken)) || bytes.Contains(payload, []byte(info.CredentialID)) {
			t.Fatal("credential or synchronizer exposed in inventory")
		}
		response, _ = syntheticRequest(t, client, http.MethodGet, running.URL+"/api/sessions", nil, "", otherSession.CSRFToken, "")
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("stale CSRF list: %d", response.StatusCode)
		}
		targetBody, _ := json.Marshal(map[string]string{"id": inventory.Sessions[1].ID})
		currentBody, _ := json.Marshal(map[string]string{"id": inventory.Sessions[0].ID})
		for _, probe := range []struct {
			name, origin, csrf string
			body               []byte
			want               int
		}{
			{"wrong origin", "https://attacker.invalid", authenticatedSession.CSRFToken, targetBody, http.StatusForbidden},
			{"wrong csrf", running.URL, otherSession.CSRFToken, targetBody, http.StatusForbidden},
			{"current session", running.URL, authenticatedSession.CSRFToken, currentBody, http.StatusConflict},
			{"injected actor", running.URL, authenticatedSession.CSRFToken, []byte(`{"actor_id":"forged","id":"aaaaaaaaaaaaaaaaaaaaaa"}`), http.StatusBadRequest},
		} {
			response, _ := syntheticRequest(t, client, http.MethodPost, running.URL+"/api/sessions/revoke", probe.body, probe.origin, probe.csrf, "")
			if response.StatusCode != probe.want {
				t.Fatalf("%s: %d want %d", probe.name, response.StatusCode, probe.want)
			}
		}
		response, _ = syntheticRequest(t, otherClient, http.MethodGet, running.URL+"/api/session", nil, "", "", "")
		if response.StatusCode != http.StatusOK {
			t.Fatal("other session revoked by a denied request")
		}
		for range 2 {
			response, _ = syntheticRequest(t, client, http.MethodPost, running.URL+"/api/sessions/revoke", targetBody, running.URL, authenticatedSession.CSRFToken, "")
			if response.StatusCode != http.StatusNoContent {
				t.Fatalf("revoke: %d", response.StatusCode)
			}
		}
		response, _ = syntheticRequest(t, otherClient, http.MethodGet, running.URL+"/api/session", nil, "", "", "")
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatal("selected session remained active")
		}
		response, _ = syntheticRequest(t, client, http.MethodGet, running.URL+"/api/session", nil, "", "", "")
		if response.StatusCode != http.StatusOK {
			t.Fatal("caller lost its session")
		}
		t.Log("PASS: HTTPS inventory and revocation; forged origin, stale CSRF and caller deletion denied; selected cookie invalidated, caller preserved.")
	})
	response, _ = syntheticRequest(t, client, http.MethodPost, running.URL+"/api/logout", nil, running.URL, "", "")
	if response.StatusCode != http.StatusForbidden || len(jar.Cookies(target)) != 1 {
		t.Fatalf("logout without CSRF token status/cookies = %d/%d", response.StatusCode, len(jar.Cookies(target)))
	}
	response, _ = syntheticRequest(t, client, http.MethodPost, running.URL+"/api/logout", nil, running.URL, authenticatedSession.CSRFToken, "")
	if response.StatusCode != http.StatusNoContent || len(jar.Cookies(target)) != 0 {
		t.Fatalf("logout did not revoke and clear the session: status=%d cookies=%d", response.StatusCode, len(jar.Cookies(target)))
	}
	response, _ = syntheticRequest(t, client, http.MethodGet, running.URL+"/api/session", nil, "", "", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session remained usable after logout: status=%d", response.StatusCode)
	}
	response, _ = syntheticRequest(t, client, http.MethodGet, running.URL+"/api/catalog", nil, "", "", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("catalog remained available after logout: status=%d", response.StatusCode)
	}

	cancel()
	select {
	case err := <-serveResult:
		if err != nil {
			t.Fatalf("graceful synthetic server shutdown: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("synthetic server did not drain before its lease was released")
	}
	if err := application.Close(); err != nil {
		t.Fatalf("close application after server and authentication shutdown: %v", err)
	}
	if _, err := os.Stat(application.syntheticRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("application did not remove its owned temporary installation: %v", err)
	}
}

func syntheticRequest(t *testing.T, client *http.Client, method, target string, body []byte, origin, csrf, host string) (*http.Response, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("create %s request: %v", method, err)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if host != "" {
		request.Host = host
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("perform %s request to %s: %v", method, target, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s response: %v", method, err)
	}
	return response, responseBody
}

func assertSyntheticSecretsAbsent(root string, secrets ...string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		artifact, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, secret := range secrets {
			if bytes.Contains(artifact, []byte(secret)) {
				return errors.New("synthetic credential material was written in plaintext")
			}
		}
		return nil
	})
}

func TestSyntheticModeRejectsPersistentDataDirectory(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "punto-de-venta")
	if err := os.WriteFile(executable, []byte("synthetic test executable"), 0o600); err != nil {
		t.Fatalf("create synthetic executable path: %v", err)
	}
	_, err := Compose(Config{
		Mode: ModeSynthetic, ListenAddress: "127.0.0.1:0", Version: "synthetic-test", ExecutablePath: executable,
		DataDirectory: filepath.Join(t.TempDir(), "restaurant-data"),
	})
	if !errors.Is(err, ErrSyntheticDataDirectory) {
		t.Fatalf("synthetic mode persistent data path error = %v; want ErrSyntheticDataDirectory", err)
	}
}
