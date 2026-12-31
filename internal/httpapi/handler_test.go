package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestHealthAndVersionEndpoints(t *testing.T) {
	handler := NewHandler("test-version")
	tests := []struct {
		name  string
		path  string
		field string
		want  string
	}{
		{name: "health", path: "/healthz", field: "status", want: "ok"},
		{name: "version", path: "/version", field: "version", want: "test-version"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
			}
			if got := response.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}

			var body map[string]string
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if got := body[test.field]; got != test.want {
				t.Fatalf("%s = %q, want %q", test.field, got, test.want)
			}
		})
	}
}

func TestHealthEndpointRejectsUnsupportedMethod(t *testing.T) {
	handler := NewHandler("test-version")
	request := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
}

func TestUnknownPathIsNotFound(t *testing.T) {
	handler := NewHandler("test-version")
	request := httptest.NewRequest(http.MethodGet, "/unknown", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestHomeServesEmbeddedFrontendAssets(t *testing.T) {
	handler := NewHandler("test-version")
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("home status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("home Content-Type = %q, want text/html", got)
	}
	index := response.Body.String()

	assets := []struct {
		name        string
		pattern     *regexp.Regexp
		contentType string
		marker      string
	}{
		{
			name:        "JavaScript",
			pattern:     regexp.MustCompile(`src="(/assets/[^"]+\.js)"`),
			contentType: "javascript",
			marker:      "Servidor local",
		},
		{
			name:        "CSS",
			pattern:     regexp.MustCompile(`href="(/assets/[^"]+\.css)"`),
			contentType: "text/css",
			marker:      ".status-panel",
		},
	}

	for _, asset := range assets {
		t.Run(asset.name, func(t *testing.T) {
			match := asset.pattern.FindStringSubmatch(index)
			if len(match) != 2 {
				t.Fatalf("index does not reference a built %s asset", asset.name)
			}

			assetRequest := httptest.NewRequest(http.MethodGet, match[1], nil)
			assetResponse := httptest.NewRecorder()
			handler.ServeHTTP(assetResponse, assetRequest)
			if assetResponse.Code != http.StatusOK {
				t.Fatalf("asset status = %d, want %d", assetResponse.Code, http.StatusOK)
			}
			if got := strings.ToLower(assetResponse.Header().Get("Content-Type")); !strings.Contains(got, asset.contentType) {
				t.Fatalf("asset Content-Type = %q, want it to contain %q", got, asset.contentType)
			}
			if !strings.Contains(assetResponse.Body.String(), asset.marker) {
				t.Fatalf("built %s asset does not contain expected application content", asset.name)
			}
		})
	}
}

func TestStaticRouteRejectsUnsupportedMethod(t *testing.T) {
	handler := NewHandler("test-version")
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
}

func TestPlaintextDemoDoesNotExposeSyntheticPageOrAuthenticationRoutes(t *testing.T) {
	handler := NewHandler("test-version")
	for _, test := range []struct {
		method string
		path   string
		status int
	}{
		{method: http.MethodGet, path: "/synthetic.html", status: http.StatusNotFound},
		{method: http.MethodGet, path: "/api/csrf", status: http.StatusNotFound},
		{method: http.MethodGet, path: "/api/session", status: http.StatusNotFound},
		{method: http.MethodGet, path: "/api/sessions", status: http.StatusNotFound},
		{method: http.MethodPost, path: "/api/sessions/revoke"},
		{method: http.MethodPost, path: "/api/login"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if test.status != 0 && response.Code != test.status {
				t.Fatalf("status = %d; want %d", response.Code, test.status)
			}
			if response.Code < http.StatusBadRequest {
				t.Fatalf("plaintext demo accepted %s %s with status %d", test.method, test.path, response.Code)
			}
			if len(response.Result().Cookies()) != 0 {
				t.Fatal("plaintext demo issued a session cookie")
			}
		})
	}
}
