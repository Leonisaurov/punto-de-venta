package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/catalogservice"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/orderservice"
	"github.com/Leonisaurov/punto-de-venta/internal/webui"
)

const (
	sessionCookieName   = "__Host-pvd_session"
	maxLoginBodyBytes   = 4096
	maxRequestBodyBytes = 8192
)

var ErrInvalidSyntheticConfig = errors.New("synthetic HTTPS handler configuration is invalid")

type TransactionRunner interface {
	Transaction(context.Context, func(*sql.Tx) error) error
}

type SyntheticConfig struct {
	ExpectedHost  string
	Transactions  TransactionRunner
	Sessions      *authentication.Service
	Catalog       *catalogservice.SessionReader
	Orders        *orderservice.Service
	SessionPolicy authentication.SessionOptions
	// FixtureShiftScopes is server-owned test configuration. The login body
	// never accepts a shift, and the normal synthetic app leaves this nil.
	FixtureShiftScopes map[credential.CredentialID]string
}

type syntheticHandler struct {
	expectedHost       string
	expectedOrigin     string
	bootstrapCSRF      string
	transactions       TransactionRunner
	sessions           *authentication.Service
	catalog            *catalogservice.SessionReader
	orders             *orderservice.Service
	sessionPolicy      authentication.SessionOptions
	fixtureShiftScopes map[credential.CredentialID]string
}

type loginRequest struct {
	CredentialID  string          `json:"credential_id"`
	Password      string          `json:"password"`
	SessionLimits json.RawMessage `json:"session_limits"`
}

type catalogResponse struct {
	Categories  []categoryResponse `json:"categories"`
	Products    []productResponse  `json:"products"`
	Permissions []string           `json:"permissions"`
}

type categoryResponse struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Active  bool   `json:"active"`
	Version string `json:"version"`
}

type productResponse struct {
	ID            string                     `json:"id"`
	Name          string                     `json:"name"`
	CategoryID    string                     `json:"category_id"`
	Price         string                     `json:"price"`
	PriceMinor    string                     `json:"price_minor"`
	Currency      string                     `json:"currency"`
	CurrencyScale uint8                      `json:"currency_scale"`
	Active        bool                       `json:"active"`
	Version       string                     `json:"version"`
	ChoiceGroups  []orderChoiceGroupResponse `json:"choice_groups"`
}

type orderChoiceGroupResponse struct {
	ID            string                      `json:"id"`
	Name          string                      `json:"name"`
	MinSelections int                         `json:"min_selections"`
	MaxSelections int                         `json:"max_selections"`
	Options       []orderChoiceOptionResponse `json:"options"`
}
type orderChoiceOptionResponse struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	PriceDeltaMinor string `json:"price_delta_minor"`
	Default         bool   `json:"default"`
}

type mutationRequest struct {
	Operation       string `json:"operation"`
	Key             string `json:"idempotency_key"`
	ID              string `json:"id"`
	ExpectedVersion string `json:"expected_version"`
	Name            string `json:"name"`
	CategoryID      string `json:"category_id"`
	PriceMinor      string `json:"price_minor"`
	CurrencyCode    string `json:"currency_code"`
	CurrencyScale   uint8  `json:"currency_scale"`
}

type orderMutationRequest struct {
	Operation              string `json:"operation"`
	Key                    string `json:"idempotency_key"`
	AccountID              string `json:"account_id,omitempty"`
	ExpectedAccountVersion string `json:"expected_account_version,omitempty"`
	TableID                string `json:"table_id,omitempty"`
	Modality               string `json:"modality,omitempty"`
	Name                   string `json:"name,omitempty"`
	ProductID              string `json:"product_id,omitempty"`
	ExpectedProductVersion string `json:"expected_product_version,omitempty"`
	Quantity               string `json:"quantity,omitempty"`
	Selections             []struct {
		GroupID   string   `json:"group_id"`
		OptionIDs []string `json:"option_ids"`
	} `json:"selections,omitempty"`
	LineID                     string   `json:"line_id,omitempty"`
	ExpectedLineVersion        string   `json:"expected_line_version,omitempty"`
	LineIDs                    []string `json:"line_ids,omitempty"`
	DestinationAccountID       string   `json:"destination_account_id,omitempty"`
	ExpectedDestinationVersion string   `json:"expected_destination_version,omitempty"`
	Lines                      []struct {
		LineID              string `json:"line_id"`
		ExpectedLineVersion string `json:"expected_line_version"`
	} `json:"lines,omitempty"`
	StationID           string `json:"station_id,omitempty"`
	TaskID              string `json:"task_id,omitempty"`
	ExpectedTaskVersion string `json:"expected_task_version,omitempty"`
	NextState           string `json:"next_state,omitempty"`
}

type preparationTaskResponse struct {
	TaskID      string `json:"task_id"`
	StationCode string `json:"station_code"`
	StepCode    string `json:"step_code"`
	State       string `json:"state"`
	Version     string `json:"version"`
}

func NewSyntheticHandler(config SyntheticConfig) (http.Handler, error) {
	if !validExpectedHost(config.ExpectedHost) || config.Transactions == nil || config.Sessions == nil || config.Catalog == nil ||
		config.SessionPolicy.AbsoluteLifetime < time.Second || config.SessionPolicy.InactivityLifetime < time.Second ||
		config.SessionPolicy.AbsoluteLifetime%time.Second != 0 || config.SessionPolicy.InactivityLifetime%time.Second != 0 ||
		config.SessionPolicy.InactivityLifetime > config.SessionPolicy.AbsoluteLifetime || !webui.HasSyntheticPage() {
		return nil, ErrInvalidSyntheticConfig
	}
	var tokenBytes [32]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		clear(tokenBytes[:])
		return nil, ErrInvalidSyntheticConfig
	}
	bootstrapCSRF := base64.RawURLEncoding.EncodeToString(tokenBytes[:])
	clear(tokenBytes[:])
	handler := &syntheticHandler{
		expectedHost: config.ExpectedHost, expectedOrigin: "https://" + config.ExpectedHost,
		bootstrapCSRF: bootstrapCSRF, transactions: config.Transactions, sessions: config.Sessions,
		catalog: config.Catalog, orders: config.Orders, sessionPolicy: config.SessionPolicy,
		fixtureShiftScopes: maps.Clone(config.FixtureShiftScopes),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/csrf", handler.getCSRF)
	mux.HandleFunc("POST /api/login", handler.login)
	mux.HandleFunc("GET /api/session", handler.sessionStatus)
	mux.HandleFunc("GET /api/sessions", handler.listOwnSessions)
	mux.HandleFunc("POST /api/sessions/revoke", handler.revokeOwnSession)
	mux.HandleFunc("POST /api/logout", handler.logout)
	mux.HandleFunc("GET /api/catalog", handler.readCatalog)
	mux.HandleFunc("POST /api/catalog/mutations", handler.mutateCatalog)
	mux.HandleFunc("POST /api/catalog/reconcile", handler.reconcileCatalog)
	mux.HandleFunc("GET /api/orders", handler.readOrders)
	mux.HandleFunc("POST /api/orders/mutations", handler.mutateOrders)
	mux.HandleFunc("POST /api/orders/reconcile", handler.reconcileOrders)
	mux.HandleFunc("GET /api/preparation/stations", handler.readPreparationStations)
	mux.HandleFunc("GET /api/preparation/queue", handler.readPreparationQueue)
	mux.Handle("GET /", webui.SyntheticHandler())
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		setSyntheticSecurityHeaders(w.Header())
		if request.ContentLength > maxRequestBodyBytes {
			http.Error(w, "solicitud demasiado grande", http.StatusRequestEntityTooLarge)
			return
		}
		request.Body = http.MaxBytesReader(w, request.Body, maxRequestBodyBytes)
		w.Header().Add("Vary", "Origin")
		if request.TLS == nil {
			http.Error(w, "HTTPS es obligatorio", http.StatusBadRequest)
			return
		}
		if request.Host != handler.expectedHost {
			http.Error(w, "host no permitido", http.StatusMisdirectedRequest)
			return
		}
		mux.ServeHTTP(w, request)
	}), nil
}

func validExpectedHost(value string) bool {
	host, port, err := net.SplitHostPort(value)
	if err != nil || host != "127.0.0.1" {
		return false
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	return err == nil && portNumber > 0
}

func setSyntheticSecurityHeaders(header http.Header) {
	header.Set("Cache-Control", "no-store")
	header.Set("Pragma", "no-cache")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
	header.Set("Cross-Origin-Opener-Policy", "same-origin")
	header.Set("Cross-Origin-Resource-Policy", "same-origin")
	header.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; img-src 'self' data:; object-src 'none'; script-src 'self'; style-src 'self'")
}

func (handler *syntheticHandler) getCSRF(w http.ResponseWriter, request *http.Request) {
	if !emptyRequestBody(request) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	writeSyntheticJSON(w, http.StatusOK, map[string]any{
		"csrf_token": handler.bootstrapCSRF,
		"session_limits": sessionLimits{
			AbsoluteSeconds:   int64(handler.sessionPolicy.AbsoluteLifetime / time.Second),
			InactivitySeconds: int64(handler.sessionPolicy.InactivityLifetime / time.Second),
		},
	})
}

func (handler *syntheticHandler) login(w http.ResponseWriter, request *http.Request) {
	if !handler.verifyOriginAndToken(request, handler.bootstrapCSRF) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	mediaType, _, mediaTypeErr := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if mediaTypeErr != nil || mediaType != "application/json" {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	request.Body = http.MaxBytesReader(w, request.Body, maxLoginBodyBytes)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var input loginRequest
	if err := decoder.Decode(&input); err != nil || !validCredentialSelector(input.CredentialID) || input.Password == "" || len(input.Password) > 1024 {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	credentialID := credential.CredentialID(input.CredentialID)
	policy, valid := restrictSessionPolicy(handler.sessionPolicy, input.SessionLimits)
	if !valid {
		http.Error(w, "Los límites de sesión deben ser positivos y no superar la política del servidor.", http.StatusBadRequest)
		return
	}
	if scope, ok := handler.fixtureShiftScopes[credentialID]; ok {
		policy.ShiftScope = scope
	}
	// Login still verifies the exact credential before assigning the server's scope.
	token, csrfToken, err := handler.sessions.LoginWithCSRF(request.Context(), credentialID, input.Password, policy)
	if err != nil {
		if request.Context().Err() != nil {
			return
		}
		if errors.Is(err, credential.ErrAuthenticationFailed) {
			http.Error(w, "No se pudo iniciar sesión.", http.StatusUnauthorized)
			return
		}
		if errors.Is(err, authentication.ErrAuthenticationBusy) || errors.Is(err, authentication.ErrSessionCapacity) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "El acceso está temporalmente ocupado. Intenta de nuevo.", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "No se pudo iniciar sesión.", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, sessionCookie(token, policy.AbsoluteLifetime))
	writeSyntheticJSON(w, http.StatusOK, map[string]any{"authenticated": true, "csrf_token": csrfToken})
}

type sessionLimits struct {
	AbsoluteSeconds   int64 `json:"absolute_seconds"`
	InactivitySeconds int64 `json:"inactivity_seconds"`
}

// Restriction is optional and applies only to the newly issued session. The
// installation/shift authority and server-configured maxima are not editable.
func restrictSessionPolicy(maximum authentication.SessionOptions, raw json.RawMessage) (authentication.SessionOptions, bool) {
	if len(raw) == 0 {
		return maximum, true
	}
	var requested sessionLimits
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&requested) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) ||
		requested.AbsoluteSeconds <= 0 || requested.InactivitySeconds <= 0 ||
		requested.AbsoluteSeconds > int64(maximum.AbsoluteLifetime/time.Second) ||
		requested.InactivitySeconds > int64(maximum.InactivityLifetime/time.Second) ||
		requested.InactivitySeconds > requested.AbsoluteSeconds {
		return authentication.SessionOptions{}, false
	}
	// Compare integers before converting to time.Duration, so even untrusted
	// huge JSON values cannot overflow the multiplication.
	maximum.AbsoluteLifetime = time.Duration(requested.AbsoluteSeconds) * time.Second
	maximum.InactivityLifetime = time.Duration(requested.InactivitySeconds) * time.Second
	return maximum, true
}

func validCredentialSelector(value string) bool {
	if len(value) != 32 {
		return false
	}
	for index := 0; index < len(value); index++ {
		if (value[index] < '0' || value[index] > '9') && (value[index] < 'a' || value[index] > 'f') {
			return false
		}
	}
	return true
}

func (handler *syntheticHandler) sessionStatus(w http.ResponseWriter, request *http.Request) {
	if !emptyRequestBody(request) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		http.Error(w, "La sesión no está activa.", http.StatusUnauthorized)
		return
	}
	access, err := handler.catalog.Inspect(request.Context(), token, false, false)
	if err != nil && !errors.Is(err, catalogservice.ErrForbidden) {
		handler.writeSessionError(w, request, err)
		return
	}
	csrfToken, err := handler.sessions.SessionCSRFToken(token)
	if err != nil {
		handler.writeSessionError(w, request, err)
		return
	}
	permissions := make([]string, 0, len(access.Permissions))
	for _, permission := range access.Permissions {
		permissions = append(permissions, string(permission))
	}
	response := map[string]any{"authenticated": true, "csrf_token": csrfToken, "permissions": permissions}
	if handler.orders != nil {
		clientContext, err := handler.orders.SessionContext(request.Context(), token)
		if err != nil {
			handler.writeSessionError(w, request, err)
			return
		}
		response["client_context"] = clientContext
	}
	writeSyntheticJSON(w, http.StatusOK, response)
}

// Self-service session management is synthetic-only. No actor or installation
// selector is accepted from the client; the live authenticated binding owns it.
func (handler *syntheticHandler) listOwnSessions(w http.ResponseWriter, request *http.Request) {
	if !emptyRequestBody(request) || request.URL.RawQuery != "" {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		handler.writeSessionError(w, request, authentication.ErrSessionInvalid)
		return
	}
	var views []authentication.OwnSession
	err := handler.transactions.Transaction(request.Context(), func(tx *sql.Tx) error {
		var err error
		views, err = handler.sessions.ListOwnSessions(request.Context(), tx, token, singleHeaderValue(request, "X-CSRF-Token"))
		return err
	})
	if errors.Is(err, authentication.ErrCSRFInvalid) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	if err != nil {
		handler.writeSessionError(w, request, err)
		return
	}
	writeSyntheticJSON(w, http.StatusOK, map[string]any{"sessions": views})
}

func (handler *syntheticHandler) revokeOwnSession(w http.ResponseWriter, request *http.Request) {
	if !handler.verifyOrigin(request) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		handler.writeSessionError(w, request, authentication.ErrSessionInvalid)
		return
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || request.URL.RawQuery != "" {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	request.Body = http.MaxBytesReader(w, request.Body, 1024)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		ID string `json:"id"`
	}
	var extra any
	if decoder.Decode(&input) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	err = handler.transactions.Transaction(request.Context(), func(tx *sql.Tx) error {
		return handler.sessions.RevokeOtherOwnSession(request.Context(), tx, token, singleHeaderValue(request, "X-CSRF-Token"), input.ID)
	})
	switch {
	case errors.Is(err, authentication.ErrCSRFInvalid):
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
	case errors.Is(err, authentication.ErrInvalidManagementID):
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
	case errors.Is(err, authentication.ErrCurrentSession):
		http.Error(w, "Usa Cerrar sesión para esta sesión.", http.StatusConflict)
	case err != nil:
		handler.writeSessionError(w, request, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (handler *syntheticHandler) logout(w http.ResponseWriter, request *http.Request) {
	if !handler.verifyOrigin(request) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	if !emptyRequestBody(request) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, hasCookie := readSessionCookie(request)
	if !hasCookie {
		if !handler.verifyCSRFHeader(request, handler.bootstrapCSRF) {
			http.Error(w, "solicitud no permitida", http.StatusForbidden)
			return
		}
		handler.clearSessionCookie(w)
		w.Header().Set("Clear-Site-Data", `"cache", "cookies"`)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var identityValid bool
	err := handler.transactions.Transaction(request.Context(), func(tx *sql.Tx) error {
		_, err := handler.sessions.ValidateCSRF(request.Context(), tx, token, singleHeaderValue(request, "X-CSRF-Token"))
		if err != nil {
			return err
		}
		identityValid = true
		return nil
	})
	if errors.Is(err, authentication.ErrCSRFInvalid) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	if err != nil && !errors.Is(err, authentication.ErrSessionInvalid) {
		http.Error(w, "No se pudo cerrar la sesión.", http.StatusServiceUnavailable)
		return
	}
	if identityValid {
		handler.sessions.RevokeSession(token)
	}
	handler.clearSessionCookie(w)
	w.Header().Set("Clear-Site-Data", `"cache", "cookies"`)
	w.WriteHeader(http.StatusNoContent)
}

func (handler *syntheticHandler) readCatalog(w http.ResponseWriter, request *http.Request) {
	if !emptyRequestBody(request) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		http.Error(w, "La sesión no está activa.", http.StatusUnauthorized)
		return
	}
	includeArchived := request.URL.Query().Get("archived") == "1"
	// Bind the UI read to the session it observed, including across tab switches.
	if request.Header.Get("X-CSRF-Token") != "" {
		expected, err := handler.sessions.SessionCSRFToken(token)
		if err != nil || !handler.verifyCSRFHeader(request, expected) {
			http.Error(w, "La sesión cambió.", http.StatusUnauthorized)
			return
		}
	}
	var data catalogservice.SessionCatalog
	var err error
	if request.URL.Query().Get("passive") == "1" {
		data, err = handler.catalog.Inspect(request.Context(), token, true, includeArchived)
	} else {
		data, err = handler.catalog.ReadWithArchived(request.Context(), token, includeArchived)
	}
	if err != nil {
		if errors.Is(err, authentication.ErrSessionInvalid) {
			http.Error(w, "La sesión no está activa.", http.StatusUnauthorized)
			return
		}
		if errors.Is(err, catalogservice.ErrForbidden) {
			http.Error(w, "No tienes permiso para consultar el catálogo.", http.StatusForbidden)
			return
		}
		if request.Context().Err() != nil {
			return
		}
		http.Error(w, "No se pudo cargar el catálogo.", http.StatusServiceUnavailable)
		return
	}
	response := catalogResponse{
		Categories:  make([]categoryResponse, 0, len(data.Categories)),
		Products:    make([]productResponse, 0, len(data.Products)),
		Permissions: make([]string, 0, len(data.Permissions)),
	}
	for _, permission := range data.Permissions {
		response.Permissions = append(response.Permissions, string(permission))
	}
	for _, category := range data.Categories {
		response.Categories = append(response.Categories, categoryResponse{ID: category.ID.String(), Name: category.Name, Active: category.IsActive, Version: strconv.FormatInt(category.Version, 10)})
	}
	// Choice rules and product revision originate in the same catalog read.
	// Explicit decimal strings preserve exact cents even beyond JS Number.
	groupsByProduct := make(map[string][]orderChoiceGroupResponse)
	for _, group := range data.ChoiceGroups {
		mapped := orderChoiceGroupResponse{ID: group.ID.String(), Name: group.Name, MinSelections: group.MinSelections, MaxSelections: group.MaxSelections, Options: make([]orderChoiceOptionResponse, 0, len(group.Options))}
		for _, option := range group.Options {
			mapped.Options = append(mapped.Options, orderChoiceOptionResponse{ID: option.ID.String(), Name: option.Name, PriceDeltaMinor: strconv.FormatInt(option.PriceDeltaMinor, 10), Default: option.IsDefault})
		}
		groupsByProduct[group.ProductID.String()] = append(groupsByProduct[group.ProductID.String()], mapped)
	}
	for _, product := range data.Products {
		price, err := formatMoney(product.BasePrice)
		if err != nil {
			http.Error(w, "No se pudo cargar el catálogo.", http.StatusServiceUnavailable)
			return
		}
		groups := groupsByProduct[product.ID.String()]
		if groups == nil {
			groups = make([]orderChoiceGroupResponse, 0)
		}
		response.Products = append(response.Products, productResponse{
			ID: product.ID.String(), Name: product.Name, CategoryID: product.CategoryID.String(),
			Price: price, PriceMinor: strconv.FormatInt(product.BasePrice.MinorUnits(), 10), Currency: product.BasePrice.Currency().Code(), CurrencyScale: product.BasePrice.Currency().Scale(), Active: product.IsActive, Version: strconv.FormatInt(product.Version, 10), ChoiceGroups: groups,
		})
	}
	writeSyntheticJSON(w, http.StatusOK, response)
}

func (handler *syntheticHandler) readOrders(w http.ResponseWriter, request *http.Request) {
	if !emptyRequestBody(request) || request.URL.RawQuery != "" {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok || handler.orders == nil {
		http.Error(w, "La sesión no está activa.", http.StatusUnauthorized)
		return
	}
	// Reject a stale client session header before returning another session's data.
	if request.Header.Get("X-CSRF-Token") != "" {
		expected, err := handler.sessions.SessionCSRFToken(token)
		if err != nil || !handler.verifyCSRFHeader(request, expected) {
			http.Error(w, "La sesión cambió.", http.StatusUnauthorized)
			return
		}
	}
	snapshot, err := handler.orders.ReadWorkspace(request.Context(), token)
	if err != nil {
		handler.writeOrderError(w, request, err)
		return
	}
	writeOrdersJSON(w, snapshot)
}

func (handler *syntheticHandler) mutateOrders(w http.ResponseWriter, request *http.Request) {
	if !handler.verifyOrigin(request) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	if handler.orders == nil || !jsonContentType(request) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		handler.writeOrderError(w, request, authentication.ErrSessionInvalid)
		return
	}
	var input orderMutationRequest
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&input) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	if !handler.validateOrderCSRF(w, request, token) {
		return
	}
	ctx := request.Context()
	var result any
	var err error
	switch input.Operation {
	case "table.create":
		var table orderservice.DiningTable
		table, err = handler.orders.CreateTable(ctx, token, orderservice.CreateTableCommand{Key: input.Key, Name: input.Name})
		result = map[string]any{"table": table}
	case "table.rename":
		var version int64
		version, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			result, err = handler.orders.UpdateTableName(ctx, token, orderservice.UpdateTableCommand{Key: input.Key, TableID: input.TableID, Name: input.Name, ExpectedVersion: version})
		}
	case "table.archive":
		var version int64
		version, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			result, err = handler.orders.ArchiveTable(ctx, token, orderservice.ArchiveTableCommand{Key: input.Key, TableID: input.TableID, ExpectedVersion: version})
		}
	case "account.open":
		var account orderservice.Account
		account, err = handler.orders.OpenAccount(ctx, token, input.Key)
		result = map[string]any{"account": account}
	case "account.modality.set":
		var version int64
		version, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			result, err = handler.orders.SetAccountModality(ctx, token, orderservice.SetAccountModalityCommand{Key: input.Key, AccountID: input.AccountID, ExpectedAccountVersion: version, Modality: input.Modality})
		}
	case "account.table.assign":
		var version int64
		version, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			result, err = handler.orders.AssignAccountTable(ctx, token, orderservice.AssignAccountTableCommand{Key: input.Key, AccountID: input.AccountID, TableID: input.TableID, ExpectedAccountVersion: version})
		}
	case "order.draft_line.add":
		var accountVersion, productVersion, quantity int64
		accountVersion, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			productVersion, err = parsePositiveOrderInt(input.ExpectedProductVersion)
		}
		if err == nil {
			quantity, err = parsePositiveOrderInt(input.Quantity)
		}
		if err == nil {
			selections := make([]orderservice.ChoiceSelection, 0, len(input.Selections))
			for _, selection := range input.Selections {
				selections = append(selections, orderservice.ChoiceSelection{GroupID: selection.GroupID, OptionIDs: selection.OptionIDs})
			}
			result, err = handler.orders.AddDraftLine(ctx, token, orderservice.AddDraftLineCommand{Key: input.Key, AccountID: input.AccountID, ExpectedAccountVersion: accountVersion, ProductID: input.ProductID, ExpectedProductVersion: productVersion, Quantity: quantity, Selections: selections})
		}
	case "order.draft_line.update":
		var accountVersion, lineVersion, quantity int64
		accountVersion, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			lineVersion, err = parsePositiveOrderInt(input.ExpectedLineVersion)
		}
		if err == nil {
			quantity, err = parsePositiveOrderInt(input.Quantity)
		}
		if err == nil {
			result, err = handler.orders.UpdateDraftLine(ctx, token, orderservice.UpdateDraftLineCommand{Key: input.Key, AccountID: input.AccountID, ExpectedAccountVersion: accountVersion, LineID: input.LineID, ExpectedLineVersion: lineVersion, Quantity: quantity})
		}
	case "account.draft.split":
		var version int64
		version, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			result, err = handler.orders.SplitDraftLines(ctx, token, orderservice.SplitAccountCommand{Key: input.Key, SourceAccountID: input.AccountID, ExpectedSourceVersion: version, LineIDs: input.LineIDs})
		}
	case "account.draft.join":
		var sourceVersion, destinationVersion int64
		sourceVersion, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			destinationVersion, err = parsePositiveOrderInt(input.ExpectedDestinationVersion)
		}
		if err == nil {
			result, err = handler.orders.JoinDraftAccounts(ctx, token, orderservice.JoinAccountsCommand{Key: input.Key, SourceAccountID: input.AccountID, DestinationAccountID: input.DestinationAccountID, ExpectedSourceVersion: sourceVersion, ExpectedDestinationVersion: destinationVersion})
		}
	case "account.confirmed_lines.move":
		var sourceVersion, destinationVersion int64
		sourceVersion, err = parsePositiveOrderInt(input.ExpectedAccountVersion)
		if err == nil {
			destinationVersion, err = parsePositiveOrderInt(input.ExpectedDestinationVersion)
		}
		lines := make([]orderservice.ConfirmedLineMove, 0, len(input.Lines))
		for _, item := range input.Lines {
			if err != nil {
				break
			}
			lineVersion, parseErr := parsePositiveOrderInt(item.ExpectedLineVersion)
			if parseErr != nil {
				err = parseErr
				break
			}
			lines = append(lines, orderservice.ConfirmedLineMove{LineID: item.LineID, ExpectedLineVersion: lineVersion})
		}
		if err == nil {
			result, err = handler.orders.MoveConfirmedLines(ctx, token, orderservice.MoveConfirmedLinesCommand{Key: input.Key, SourceAccountID: input.AccountID, DestinationAccountID: input.DestinationAccountID, ExpectedSourceVersion: sourceVersion, ExpectedDestinationVersion: destinationVersion, Lines: lines})
		}
	case "preparation.task.transition":
		var version int64
		version, err = parsePositiveOrderInt(input.ExpectedTaskVersion)
		if err == nil {
			var mutation orderservice.MutationResult
			mutation, err = handler.orders.AdvancePreparationTask(ctx, token, input.Key, input.TaskID, version, input.NextState)
			if err == nil {
				result, err = preparationTaskResult(mutation)
			}
		}
	default:
		http.Error(w, "operación inválida", http.StatusBadRequest)
		return
	}
	if err != nil {
		handler.writeOrderError(w, request, err)
		return
	}
	writeOrdersJSON(w, result)
}

func (handler *syntheticHandler) reconcileOrders(w http.ResponseWriter, request *http.Request) {
	if !handler.verifyOrigin(request) || handler.orders == nil || !jsonContentType(request) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		handler.writeOrderError(w, request, authentication.ErrSessionInvalid)
		return
	}
	var input orderMutationRequest
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&input) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	if !handler.validateOrderCSRF(w, request, token) {
		return
	}
	parse := func(raw string) (int64, error) {
		if raw == "" {
			return 0, nil
		}
		return strconv.ParseInt(raw, 10, 64)
	}
	av, err := parse(input.ExpectedAccountVersion)
	if err != nil {
		http.Error(w, "versión inválida", http.StatusBadRequest)
		return
	}
	pv, err := parse(input.ExpectedProductVersion)
	if err != nil {
		http.Error(w, "versión inválida", http.StatusBadRequest)
		return
	}
	q, err := parse(input.Quantity)
	if err != nil {
		http.Error(w, "cantidad inválida", http.StatusBadRequest)
		return
	}
	lv, err := parse(input.ExpectedLineVersion)
	if err != nil {
		http.Error(w, "versión inválida", http.StatusBadRequest)
		return
	}
	dv, err := parse(input.ExpectedDestinationVersion)
	if err != nil {
		http.Error(w, "versión inválida", http.StatusBadRequest)
		return
	}
	selections := make([]orderservice.ChoiceSelection, 0, len(input.Selections))
	for _, selection := range input.Selections {
		selections = append(selections, orderservice.ChoiceSelection{GroupID: selection.GroupID, OptionIDs: selection.OptionIDs})
	}
	confirmedLines := make([]orderservice.ConfirmedLineMove, 0, len(input.Lines))
	for _, item := range input.Lines {
		lineVersion, parseErr := parse(item.ExpectedLineVersion)
		if parseErr != nil {
			http.Error(w, "versión inválida", http.StatusBadRequest)
			return
		}
		confirmedLines = append(confirmedLines, orderservice.ConfirmedLineMove{LineID: item.LineID, ExpectedLineVersion: lineVersion})
	}
	if input.Operation == "preparation.task.transition" {
		taskVersion, parseErr := parsePositiveOrderInt(input.ExpectedTaskVersion)
		if parseErr != nil {
			http.Error(w, "versión inválida", http.StatusBadRequest)
			return
		}
		stationID := request.URL.Query().Get("station_id")
		reconciliation, reconcileErr := handler.orders.ReconcilePreparationTask(request.Context(), token, stationID, input.Key, input.TaskID, taskVersion, input.NextState)
		if reconcileErr != nil {
			handler.writeOrderError(w, request, reconcileErr)
			return
		}
		if !reconciliation.Confirmed {
			writeOrdersJSON(w, map[string]any{"confirmed": false})
			return
		}
		var saved orderservice.MutationResult
		if json.Unmarshal(reconciliation.Result, &saved) != nil {
			handler.writeOrderError(w, request, orderservice.ErrPersistence)
			return
		}
		safe, safeErr := preparationTaskResult(saved)
		if safeErr != nil {
			handler.writeOrderError(w, request, safeErr)
			return
		}
		writeOrdersJSON(w, map[string]any{"confirmed": true, "result": safe})
		return
	}
	result, err := handler.orders.ReconcileMutation(request.Context(), token, orderservice.ReconcileCommand{Operation: input.Operation, Key: input.Key, AccountID: input.AccountID, SourceAccountID: input.AccountID, TableID: input.TableID, Modality: input.Modality, Name: input.Name, ExpectedAccountVersion: av, ProductID: input.ProductID, ExpectedProductVersion: pv, Quantity: q, Selections: selections, LineID: input.LineID, ExpectedLineVersion: lv, LineIDs: input.LineIDs, DestinationAccountID: input.DestinationAccountID, ExpectedDestinationVersion: dv, Lines: confirmedLines})
	if err != nil {
		handler.writeOrderError(w, request, err)
		return
	}
	writeOrdersJSON(w, result)
}

func preparationTaskResult(result orderservice.MutationResult) (preparationTaskResponse, error) {
	if result.PreparationTask == nil {
		return preparationTaskResponse{}, orderservice.ErrPersistence
	}
	task := result.PreparationTask
	return preparationTaskResponse{TaskID: task.ID.String(), StationCode: task.StationCode, StepCode: task.StepCode, State: task.State, Version: strconv.FormatInt(task.Version, 10)}, nil
}

func (handler *syntheticHandler) readPreparationStations(w http.ResponseWriter, request *http.Request) {
	if !emptyRequestBody(request) || request.URL.RawQuery != "" || handler.orders == nil {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		handler.writeOrderError(w, request, authentication.ErrSessionInvalid)
		return
	}
	if request.Header.Get("X-CSRF-Token") != "" {
		expected, err := handler.sessions.SessionCSRFToken(token)
		if err != nil || !handler.verifyCSRFHeader(request, expected) {
			handler.writeOrderError(w, request, authentication.ErrSessionInvalid)
			return
		}
	}
	stations, err := handler.orders.ListPreparationStations(request.Context(), token)
	if err != nil {
		handler.writeOrderError(w, request, err)
		return
	}
	writeOrdersJSON(w, map[string]any{"stations": stations})
}

func (handler *syntheticHandler) readPreparationQueue(w http.ResponseWriter, request *http.Request) {
	if !emptyRequestBody(request) || handler.orders == nil {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	query := request.URL.Query()
	stationValues := query["station_id"]
	lane := "active"
	if values, ok := query["lane"]; ok {
		if len(values) != 1 {
			http.Error(w, "solicitud inválida", http.StatusBadRequest)
			return
		}
		lane = values[0]
	}
	cursor := ""
	if values, ok := query["cursor"]; ok {
		if len(values) != 1 {
			http.Error(w, "solicitud inválida", http.StatusBadRequest)
			return
		}
		cursor = values[0]
	}
	for key := range query {
		if key != "station_id" && key != "lane" && key != "cursor" {
			http.Error(w, "solicitud inválida", http.StatusBadRequest)
			return
		}
	}
	if len(stationValues) != 1 || stationValues[0] == "" {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	stationID := stationValues[0]
	token, ok := readSessionCookie(request)
	if !ok {
		handler.writeOrderError(w, request, authentication.ErrSessionInvalid)
		return
	}
	if request.Header.Get("X-CSRF-Token") != "" {
		expected, err := handler.sessions.SessionCSRFToken(token)
		if err != nil || !handler.verifyCSRFHeader(request, expected) {
			handler.writeOrderError(w, request, authentication.ErrSessionInvalid)
			return
		}
	}
	page, err := handler.orders.ReadPreparationQueuePage(request.Context(), token, stationID, lane, cursor)
	if err != nil {
		handler.writeOrderError(w, request, err)
		return
	}
	writeOrdersJSON(w, page)
}

func (handler *syntheticHandler) validateOrderCSRF(w http.ResponseWriter, request *http.Request, token authentication.SessionToken) bool {
	err := handler.transactions.Transaction(request.Context(), func(tx *sql.Tx) error {
		_, err := handler.sessions.ValidateCSRF(request.Context(), tx, token, singleHeaderValue(request, "X-CSRF-Token"))
		return err
	})
	if errors.Is(err, authentication.ErrCSRFInvalid) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return false
	}
	if err != nil {
		handler.writeSessionError(w, request, err)
		return false
	}
	return true
}

func (handler *syntheticHandler) writeOrderError(w http.ResponseWriter, request *http.Request, err error) {
	status, code, message := http.StatusBadRequest, "invalid_command", "No se pudo procesar la operación."
	switch {
	case errors.Is(err, authentication.ErrSessionInvalid):
		status, code, message = http.StatusUnauthorized, "session_invalid", "La sesión no está activa."
	case errors.Is(err, orderservice.ErrForbidden):
		status, code, message = http.StatusForbidden, "forbidden", "No tienes permiso para esta operación."
	case errors.Is(err, orderservice.ErrVersionConflict):
		status, code, message = http.StatusConflict, "version_conflict", "La cuenta o cotización cambió; revisa el estado actual."
	case errors.Is(err, orderservice.ErrIdempotencyConflict):
		status, code, message = http.StatusConflict, "idempotency_conflict", "La clave ya se usó para otra intención."
	case errors.Is(err, orderservice.ErrNotFound):
		status, code, message = http.StatusNotFound, "not_found", "No se encontró el registro."
	case errors.Is(err, orderservice.ErrInvalidQuantity):
		status, code, message = http.StatusBadRequest, "invalid_quantity", "La cantidad debe ser positiva."
	// These typed domain rejections are returned before commit (or after
	// rollback). An exact already-committed command replays before apply.
	case errors.Is(err, orderservice.ErrInvalidCommand):
		status, code, message = http.StatusBadRequest, "invalid_command", "Revisa los datos de la operación."
	case errors.Is(err, orderservice.ErrAmountOverflow):
		status, code, message = http.StatusBadRequest, "amount_overflow", "El importe supera el máximo admitido. Reduce la cantidad."
	case errors.Is(err, orderservice.ErrCurrencyMismatch):
		status, code, message = http.StatusBadRequest, "currency_mismatch", "La moneda del producto no coincide con la cuenta."
	case errors.Is(err, orderservice.ErrChoiceRequired):
		status, code, message = http.StatusBadRequest, "choice_required", "Falta una opción obligatoria."
	case errors.Is(err, orderservice.ErrInvalidChoice):
		status, code, message = http.StatusBadRequest, "invalid_choice", "Revisa las opciones vigentes del producto."
	case errors.Is(err, orderservice.ErrAlreadyConfirmed):
		status, code, message = http.StatusConflict, "already_confirmed", "La cuenta ya está confirmada."
	case errors.Is(err, orderservice.ErrAccountJoined):
		status, code, message = http.StatusConflict, "account_joined", "La cuenta se integró en otra cuenta. Actualiza la vista antes de continuar."
	case errors.Is(err, orderservice.ErrVersionExhausted):
		status, code, message = http.StatusConflict, "version_exhausted", "El registro alcanzó el máximo de versiones."
	case errors.Is(err, orderservice.ErrInsufficientStock):
		status, code, message = http.StatusConflict, "insufficient_stock", "No hay suficientes existencias disponibles."
	case errors.Is(err, orderservice.ErrInventoryReserved):
		status, code, message = http.StatusConflict, "inventory_reserved", "Existen unidades reservadas."
	case err == nil:
		status, code, message = http.StatusInternalServerError, "internal", "No se pudo procesar la operación."
	case request.Context().Err() != nil:
		return
	default:
		status, code, message = http.StatusServiceUnavailable, "unavailable", "No se pudo completar la operación."
	}
	writeSyntheticJSON(w, status, map[string]string{"code": code, "message": message})
}

func parsePositiveOrderInt(value string) (int64, error) {
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed <= 0 {
		return 0, orderservice.ErrInvalidCommand
	}
	return parsed, nil
}
func jsonContentType(request *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

func (handler *syntheticHandler) mutateCatalog(w http.ResponseWriter, request *http.Request) {
	handler.catalogCommand(w, request, false)
}
func (handler *syntheticHandler) reconcileCatalog(w http.ResponseWriter, request *http.Request) {
	handler.catalogCommand(w, request, true)
}
func (handler *syntheticHandler) catalogCommand(w http.ResponseWriter, request *http.Request, reconcile bool) {
	if !handler.verifyOrigin(request) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	if !strings.HasPrefix(request.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	token, ok := readSessionCookie(request)
	if !ok {
		http.Error(w, "La sesión no está activa.", http.StatusUnauthorized)
		return
	}
	var input mutationRequest
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		http.Error(w, "solicitud inválida", http.StatusBadRequest)
		return
	}
	var expected int64
	if input.ExpectedVersion != "" {
		value, err := strconv.ParseInt(input.ExpectedVersion, 10, 64)
		if err != nil {
			http.Error(w, "versión inválida", http.StatusBadRequest)
			return
		}
		expected = value
	}
	if input.Operation == "product.price.modify" && (input.PriceMinor == "" || input.CurrencyCode != "MXN" || input.CurrencyScale != 2 || input.ExpectedVersion == "") {
		http.Error(w, "precio o versión inválidos", http.StatusBadRequest)
		return
	}
	var minor int64
	if input.PriceMinor != "" {
		value, err := strconv.ParseInt(input.PriceMinor, 10, 64)
		if err != nil {
			http.Error(w, "precio inválido", http.StatusBadRequest)
			return
		}
		minor = value
	}
	csrf := singleHeaderValue(request, "X-CSRF-Token")
	err := handler.transactions.Transaction(request.Context(), func(tx *sql.Tx) error {
		_, err := handler.sessions.ValidateCSRF(request.Context(), tx, token, csrf)
		return err
	})
	if errors.Is(err, authentication.ErrCSRFInvalid) {
		http.Error(w, "solicitud no permitida", http.StatusForbidden)
		return
	}
	if err != nil {
		handler.writeSessionError(w, request, err)
		return
	}
	command := catalogservice.SessionCommand{Operation: input.Operation, Key: input.Key, ID: input.ID, ExpectedVersion: expected, Name: input.Name, CategoryID: input.CategoryID, PriceMinor: minor, CurrencyCode: input.CurrencyCode, CurrencyScale: input.CurrencyScale, PriceOmitted: input.PriceMinor == ""}
	if reconcile {
		result, err := handler.catalog.Reconcile(request.Context(), token, command)
		if err != nil {
			switch {
			case errors.Is(err, authentication.ErrSessionInvalid):
				handler.writeSessionError(w, request, err)
			case errors.Is(err, catalogservice.ErrForbidden):
				http.Error(w, "No tienes permiso para consultar este cambio.", http.StatusForbidden)
			default:
				http.Error(w, "No se pudo confirmar el cambio.", http.StatusServiceUnavailable)
			}
			return
		}
		writeSyntheticJSON(w, http.StatusOK, map[string]bool{"confirmed": result.State == catalogservice.ReconciliationConfirmed})
		return
	}
	result, err := handler.catalog.Mutate(request.Context(), token, command)
	if err != nil {
		status := http.StatusServiceUnavailable
		message := "No se pudo guardar el cambio."
		definitive := false
		switch {
		case errors.Is(err, authentication.ErrSessionInvalid):
			status = http.StatusUnauthorized
			message = "La sesión no está activa."
		case errors.Is(err, catalogservice.ErrForbidden):
			status = http.StatusForbidden
			message = "No tienes permiso para realizar este cambio."
		case errors.Is(err, catalogservice.ErrVersionConflict):
			status = http.StatusConflict
			definitive = true
			message = "El registro cambió. Actualiza el catálogo e inténtalo de nuevo."
		case errors.Is(err, catalogservice.ErrDuplicateName):
			status = http.StatusConflict
			definitive = true
			message = "Ya existe un registro activo con ese nombre."
		case errors.Is(err, catalogservice.ErrIdempotencyConflict):
			status = http.StatusConflict
			message = "La clave de operación ya se usó para otro cambio."
		case errors.Is(err, catalogservice.ErrMissingPrice):
			status, definitive = http.StatusBadRequest, true
			message = "Indica el precio inicial explícitamente; cero es válido."
		case errors.Is(err, catalogservice.ErrInvalidCommand), errors.Is(err, catalogservice.ErrInvalidName), errors.Is(err, catalogservice.ErrInvalidPrice), errors.Is(err, catalogservice.ErrInvalidState), errors.Is(err, catalogservice.ErrNotFound), errors.Is(err, catalogservice.ErrVersionExhausted), errors.Is(err, catalogservice.ErrCurrencyMismatch):
			status, definitive = http.StatusBadRequest, true
		case request.Context().Err() != nil:
			return
		}
		if definitive {
			w.Header().Set("X-PVD-Catalog-Rejected", "1")
		}
		http.Error(w, message, status)
		return
	}
	writeSyntheticJSON(w, http.StatusOK, json.RawMessage(result))
}

func formatMoney(amount money.Money) (string, error) {
	if !amount.Valid() {
		return "", money.ErrInvalidAmount
	}
	minor := strconv.FormatInt(amount.MinorUnits(), 10)
	negative := strings.HasPrefix(minor, "-")
	digits := strings.TrimPrefix(minor, "-")
	scale := int(amount.Currency().Scale())
	if scale > 0 {
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale+1-len(digits)) + digits
		}
		separator := len(digits) - scale
		digits = digits[:separator] + "." + digits[separator:]
	}
	if negative {
		digits = "-" + digits
	}
	return digits, nil
}

func readSessionCookie(request *http.Request) (authentication.SessionToken, bool) {
	var token authentication.SessionToken
	count := 0
	for _, cookie := range request.Cookies() {
		if cookie.Name == sessionCookieName {
			count++
			token = authentication.SessionToken(cookie.Value)
		}
	}
	return token, count == 1 && token != ""
}

func sessionCookie(token authentication.SessionToken, lifetime time.Duration) *http.Cookie {
	return &http.Cookie{
		Name: sessionCookieName, Value: string(token), Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(lifetime.Seconds()),
		Expires: time.Now().Add(lifetime).UTC(),
	}
}

func (handler *syntheticHandler) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1, Expires: time.Unix(1, 0).UTC(),
	})
}

func (handler *syntheticHandler) verifyOriginAndToken(request *http.Request, expectedToken string) bool {
	return handler.verifyOrigin(request) && handler.verifyCSRFHeader(request, expectedToken)
}

func (handler *syntheticHandler) verifyOrigin(request *http.Request) bool {
	values := request.Header.Values("Origin")
	return len(values) == 1 && values[0] == handler.expectedOrigin
}

func (handler *syntheticHandler) verifyCSRFHeader(request *http.Request, expectedToken string) bool {
	value := singleHeaderValue(request, "X-CSRF-Token")
	return len(value) == len(expectedToken) && subtle.ConstantTimeCompare([]byte(value), []byte(expectedToken)) == 1
}

func singleHeaderValue(request *http.Request, name string) string {
	values := request.Header.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func emptyRequestBody(request *http.Request) bool {
	return request.ContentLength == 0 && len(request.TransferEncoding) == 0
}

func (handler *syntheticHandler) writeSessionError(w http.ResponseWriter, request *http.Request, err error) {
	if errors.Is(err, authentication.ErrSessionInvalid) || errors.Is(err, credential.ErrAuthenticationFailed) {
		if request.Method != http.MethodGet {
			handler.clearSessionCookie(w)
		}
		http.Error(w, "La sesión no está activa.", http.StatusUnauthorized)
		return
	}
	if request.Context().Err() != nil {
		return
	}
	http.Error(w, "No se pudo validar la sesión.", http.StatusServiceUnavailable)
}

func writeSyntheticJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
