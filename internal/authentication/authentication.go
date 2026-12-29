package authentication

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Leonisaurov/punto-de-venta/internal/credential"
)

const (
	maxAuthenticationKDFs     = 1
	maxProcessQueuedKDFs      = 8
	maxTrackedCredentialIDs   = 256
	maxTrackedInstallations   = 16
	maxSessionRecords         = 1024
	maxFailedAttempts         = 20
	maxCooldown               = time.Hour
	maxAttemptStateTTL        = 24 * time.Hour
	maxSessionLifetime        = 30 * 24 * time.Hour
	maxInstallationScopeBytes = 128
)

var (
	ErrInvalidConfig               = errors.New("authentication configuration is invalid")
	ErrAuthenticationBusy          = errors.New("authentication is temporarily unavailable")
	ErrCSRFInvalid                 = errors.New("request verification failed")
	ErrServiceClosed               = errors.New("authentication service is closed")
	processAuthenticationAdmission = &admission{
		accepted: make(chan struct{}, maxAuthenticationKDFs+maxProcessQueuedKDFs),
		active:   make(chan struct{}, maxAuthenticationKDFs),
	}
	processAttemptRegistryMu sync.Mutex
	processAttemptRegistry   = make(map[string]attemptRegistryEntry)
)

// Config contains finite process-local admission and session limits. These
// values are configuration inputs, not qualified production defaults.
type Config struct {
	MaxActiveKDFs          int
	MaxQueuedVerifications int
	MaxFailedAttempts      int
	FailureCooldown        time.Duration
	AttemptStateTTL        time.Duration
	MaxTrackedCredentials  int
	MaxSessions            int
	MaxSessionsPerActor    int
	MaxAbsoluteLifetime    time.Duration
	MaxInactivityLifetime  time.Duration
	InstallationScope      string
	Now                    func() time.Time
}

// SyntheticConfig returns the bounded experimental policy used by isolated
// tests. It is not a production authentication or session policy.
func SyntheticConfig() Config {
	return Config{
		MaxActiveKDFs:          1,
		MaxQueuedVerifications: 3,
		MaxFailedAttempts:      5,
		FailureCooldown:        time.Minute,
		AttemptStateTTL:        15 * time.Minute,
		MaxTrackedCredentials:  256,
		MaxSessions:            128,
		MaxSessionsPerActor:    4,
		MaxAbsoluteLifetime:    8 * time.Hour,
		MaxInactivityLifetime:  30 * time.Minute,
		InstallationScope:      "synthetic-installation",
		Now:                    time.Now,
	}
}

type Service struct {
	verifier  *credential.Verifier
	config    Config
	attempts  *attemptLimiter
	admission *admission

	mu               sync.Mutex
	sessions         map[[32]byte]sessionRecord
	lastObservedTime time.Time
	closed           bool
	done             chan struct{}
}

// NewService creates an isolated authentication boundary around the existing
// password verifier. It introduces no login endpoint or persistent sessions.
func NewService(verifier *credential.Verifier, config Config) (*Service, error) {
	if verifier == nil || !validConfig(config) {
		return nil, ErrInvalidConfig
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	systemConfig := config
	attempts, err := processAttemptLimiter(systemConfig)
	if err != nil {
		return nil, err
	}
	return &Service{
		verifier:  verifier,
		config:    systemConfig,
		attempts:  attempts,
		admission: newAdmission(systemConfig.MaxActiveKDFs, systemConfig.MaxQueuedVerifications),
		sessions:  make(map[[32]byte]sessionRecord),
		done:      make(chan struct{}),
	}, nil
}

func validConfig(config Config) bool {
	return config.MaxActiveKDFs == maxAuthenticationKDFs &&
		config.MaxQueuedVerifications >= 0 && config.MaxQueuedVerifications <= maxProcessQueuedKDFs &&
		config.MaxFailedAttempts >= 1 && config.MaxFailedAttempts <= maxFailedAttempts &&
		config.FailureCooldown > 0 && config.FailureCooldown <= maxCooldown &&
		config.AttemptStateTTL >= config.FailureCooldown && config.AttemptStateTTL <= maxAttemptStateTTL &&
		config.MaxTrackedCredentials >= 1 && config.MaxTrackedCredentials <= maxTrackedCredentialIDs &&
		config.MaxSessions >= 1 && config.MaxSessions <= maxSessionRecords &&
		config.MaxSessionsPerActor >= 1 && config.MaxSessionsPerActor <= config.MaxSessions &&
		config.MaxAbsoluteLifetime > 0 && config.MaxAbsoluteLifetime <= maxSessionLifetime &&
		config.MaxInactivityLifetime > 0 && config.MaxInactivityLifetime <= config.MaxAbsoluteLifetime &&
		validLabel(config.InstallationScope, maxInstallationScopeBytes)
}

// Login performs bounded password verification and returns an opaque session
// token only after the exact verified credential generation is revalidated.
func (service *Service) Login(ctx context.Context, credentialID credential.CredentialID, password string, options SessionOptions) (SessionToken, error) {
	if service == nil || service.verifier == nil {
		return "", ErrInvalidConfig
	}
	if ctx == nil {
		return "", credential.ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := service.validateSessionOptions(options); err != nil {
		return "", err
	}
	if service.isClosed() {
		return "", ErrServiceClosed
	}
	releaseAdmission, err := service.admission.acquire(ctx, service.done)
	if err != nil {
		return "", err
	}
	defer releaseAdmission()
	if err := ctx.Err(); err != nil {
		return "", err
	}

	known, err := service.verifier.CredentialExists(ctx, credentialID)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return "", contextErr
		}
		return "", ErrAuthenticationBusy
	}
	reservation, err := service.attempts.begin(known, credentialID, service.config.Now())
	if err != nil {
		return "", err
	}
	result := attemptNeutral
	defer func() { reservation.finish(result, service.config.Now()) }()

	verified, err := service.verifier.VerifyPasswordProof(ctx, credentialID, password)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return "", contextErr
		}
		if errors.Is(err, credential.ErrAuthenticationFailed) {
			result = attemptFailed
			return "", credential.ErrAuthenticationFailed
		}
		if errors.Is(err, credential.ErrVerificationBusy) || errors.Is(err, credential.ErrCredentialStateUnavailable) {
			return "", ErrAuthenticationBusy
		}
		return "", ErrAuthenticationBusy
	}

	token, err := service.issueSession(ctx, verified, options)
	if err != nil {
		if errors.Is(err, credential.ErrAuthenticationFailed) {
			result = attemptFailed
			return "", credential.ErrAuthenticationFailed
		}
		return "", err
	}
	result = attemptSucceeded
	return token, nil
}

// LoginWithCSRF returns a session-bound request token for browser clients. The
// session token remains separate and must only be sent in an HttpOnly cookie.
func (service *Service) LoginWithCSRF(ctx context.Context, credentialID credential.CredentialID, password string, options SessionOptions) (SessionToken, string, error) {
	token, err := service.Login(ctx, credentialID, password, options)
	if err != nil {
		return "", "", err
	}
	if err := ctx.Err(); err != nil {
		service.RevokeSession(token)
		return "", "", err
	}
	csrfToken, err := service.SessionCSRFToken(token)
	if err != nil {
		service.RevokeSession(token)
		return "", "", ErrSessionInvalid
	}
	if err := ctx.Err(); err != nil {
		service.RevokeSession(token)
		return "", "", err
	}
	return token, csrfToken, nil
}

func (service *Service) validateSessionOptions(options SessionOptions) error {
	if options.AbsoluteLifetime <= 0 || options.AbsoluteLifetime > service.config.MaxAbsoluteLifetime ||
		options.InactivityLifetime <= 0 || options.InactivityLifetime > service.config.MaxInactivityLifetime ||
		(options.ShiftScope != "" && !validLabel(options.ShiftScope, maxInstallationScopeBytes)) {
		return ErrInvalidSessionPolicy
	}
	return nil
}

func (service *Service) isClosed() bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.closed
}

func validLabel(value string, limit int) bool {
	if value == "" || len(value) > limit || strings.TrimSpace(value) != value {
		return false
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return false
		}
	}
	return true
}

type admission struct {
	accepted chan struct{}
	active   chan struct{}
	process  *admission
}

func newAdmission(maxActive, maxQueued int) *admission {
	return &admission{
		accepted: make(chan struct{}, maxActive+maxQueued),
		active:   make(chan struct{}, maxActive),
		process:  processAuthenticationAdmission,
	}
}

func (admission *admission) acquire(ctx context.Context, done <-chan struct{}) (func(), error) {
	if admission.process != nil {
		processQueueRelease, err := admission.process.reserve(ctx, done)
		if err != nil {
			return nil, err
		}
		localRelease, err := admission.acquireOne(ctx, done)
		if err != nil {
			processQueueRelease()
			return nil, err
		}
		processActiveRelease, err := admission.process.acquireActive(ctx, done)
		if err != nil {
			localRelease()
			processQueueRelease()
			return nil, err
		}
		return func() {
			localRelease()
			processActiveRelease()
			processQueueRelease()
		}, nil
	}
	return admission.acquireOne(ctx, done)
}

func (admission *admission) reserve(ctx context.Context, done <-chan struct{}) (func(), error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return nil, ErrServiceClosed
	case admission.accepted <- struct{}{}:
	default:
		return nil, ErrAuthenticationBusy
	}
	return func() { <-admission.accepted }, nil
}

func (admission *admission) acquireActive(ctx context.Context, done <-chan struct{}) (func(), error) {
	select {
	case admission.active <- struct{}{}:
		select {
		case <-done:
			<-admission.active
			return nil, ErrServiceClosed
		default:
		}
		if err := ctx.Err(); err != nil {
			<-admission.active
			return nil, err
		}
		return func() { <-admission.active }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return nil, ErrServiceClosed
	}
}

func (admission *admission) acquireOne(ctx context.Context, done <-chan struct{}) (func(), error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return nil, ErrServiceClosed
	case admission.accepted <- struct{}{}:
	default:
		return nil, ErrAuthenticationBusy
	}
	accepted := true
	active := false
	release := func() {
		if active {
			<-admission.active
		}
		if accepted {
			<-admission.accepted
		}
	}
	select {
	case admission.active <- struct{}{}:
		active = true
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	case <-done:
		release()
		return nil, ErrServiceClosed
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	select {
	case <-done:
		release()
		return nil, ErrServiceClosed
	default:
	}
	return release, nil
}

type attemptResult uint8

const (
	attemptNeutral attemptResult = iota
	attemptFailed
	attemptSucceeded
)

type attemptState struct {
	failures      int
	inFlight      int
	lastTouched   time.Time
	cooldownUntil time.Time
}

type attemptLimiter struct {
	mu         sync.Mutex
	states     map[credential.CredentialID]*attemptState
	unknown    *attemptState
	maxFailed  int
	cooldown   time.Duration
	stateTTL   time.Duration
	maxTracked int
}

type attemptReservation struct {
	limiter *attemptLimiter
	key     credential.CredentialID
	known   bool
	state   *attemptState
}

func newAttemptLimiter(config Config) *attemptLimiter {
	return &attemptLimiter{
		states:     make(map[credential.CredentialID]*attemptState),
		unknown:    &attemptState{},
		maxFailed:  config.MaxFailedAttempts,
		cooldown:   config.FailureCooldown,
		stateTTL:   config.AttemptStateTTL,
		maxTracked: config.MaxTrackedCredentials,
	}
}

func (limiter *attemptLimiter) begin(known bool, credentialID credential.CredentialID, now time.Time) (*attemptReservation, error) {
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	limiter.expire(now)

	state := limiter.unknown
	if known {
		state = limiter.states[credentialID]
		if state == nil {
			if len(limiter.states) >= limiter.maxTracked {
				return nil, ErrAuthenticationBusy
			}
			state = &attemptState{}
			limiter.states[credentialID] = state
		}
	}
	if now.Before(state.lastTouched) {
		return nil, credential.ErrAuthenticationFailed
	}
	if !state.cooldownUntil.IsZero() {
		if now.Before(state.cooldownUntil) {
			return nil, credential.ErrAuthenticationFailed
		}
		state.failures = 0
		state.cooldownUntil = time.Time{}
	}
	if state.failures >= limiter.maxFailed || state.failures+state.inFlight >= limiter.maxFailed {
		if state.inFlight == 0 && state.cooldownUntil.IsZero() {
			state.cooldownUntil = now.Add(limiter.cooldown)
		}
		return nil, credential.ErrAuthenticationFailed
	}
	state.inFlight++
	state.lastTouched = now
	return &attemptReservation{limiter: limiter, key: credentialID, known: known, state: state}, nil
}

func (reservation *attemptReservation) finish(result attemptResult, now time.Time) {
	limiter := reservation.limiter
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	state := reservation.state
	if state.inFlight > 0 {
		state.inFlight--
	}
	if now.Before(state.lastTouched) {
		now = state.lastTouched
	}
	state.lastTouched = now
	switch result {
	case attemptFailed:
		state.failures++
		if state.failures >= limiter.maxFailed {
			state.cooldownUntil = now.Add(limiter.cooldown)
		}
	case attemptSucceeded:
		state.failures = 0
		state.cooldownUntil = time.Time{}
	}
	if reservation.known && state.inFlight == 0 && state.failures == 0 && state.cooldownUntil.IsZero() && limiter.states[reservation.key] == state {
		delete(limiter.states, reservation.key)
	}
}

func (limiter *attemptLimiter) expire(now time.Time) {
	for credentialID, state := range limiter.states {
		if state.inFlight == 0 && !now.Before(state.lastTouched.Add(limiter.stateTTL)) && !now.Before(state.cooldownUntil) {
			delete(limiter.states, credentialID)
		}
	}
	if limiter.unknown.inFlight == 0 && !now.Before(limiter.unknown.lastTouched.Add(limiter.stateTTL)) && !now.Before(limiter.unknown.cooldownUntil) {
		limiter.unknown = &attemptState{}
	}
}

type attemptRegistryEntry struct {
	limiter    *attemptLimiter
	maxFailed  int
	cooldown   time.Duration
	stateTTL   time.Duration
	maxTracked int
}

func processAttemptLimiter(config Config) (*attemptLimiter, error) {
	processAttemptRegistryMu.Lock()
	defer processAttemptRegistryMu.Unlock()
	if existing, ok := processAttemptRegistry[config.InstallationScope]; ok {
		if existing.maxFailed != config.MaxFailedAttempts || existing.cooldown != config.FailureCooldown || existing.stateTTL != config.AttemptStateTTL || existing.maxTracked != config.MaxTrackedCredentials {
			return nil, ErrInvalidConfig
		}
		return existing.limiter, nil
	}
	if len(processAttemptRegistry) >= maxTrackedInstallations {
		return nil, ErrInvalidConfig
	}
	limiter := newAttemptLimiter(config)
	processAttemptRegistry[config.InstallationScope] = attemptRegistryEntry{
		limiter:    limiter,
		maxFailed:  config.MaxFailedAttempts,
		cooldown:   config.FailureCooldown,
		stateTTL:   config.AttemptStateTTL,
		maxTracked: config.MaxTrackedCredentials,
	}
	return limiter, nil
}
