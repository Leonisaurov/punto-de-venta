package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

const shutdownTimeout = 5 * time.Second

var ErrInvalidTLSConfig = errors.New("servidor HTTPS requiere una configuración TLS válida")

func Run(ctx context.Context, address string, handler http.Handler) error {
	if ctx == nil {
		return errors.New("se requiere un contexto HTTP")
	}
	if handler == nil {
		return errors.New("se requiere un handler HTTP")
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("no se pudo escuchar en %q: %w", address, err)
	}
	defer listener.Close()

	return Serve(ctx, listener, handler)
}

func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	return serveWithTimeout(ctx, listener, handler, shutdownTimeout)
}

func serveWithTimeout(ctx context.Context, listener net.Listener, handler http.Handler, timeout time.Duration) error {
	if ctx == nil {
		return errors.New("se requiere un contexto HTTP")
	}
	if listener == nil {
		return errors.New("se requiere un listener HTTP")
	}
	if handler == nil {
		return errors.New("se requiere un handler HTTP")
	}
	if timeout <= 0 {
		return errors.New("se requiere un plazo de cierre HTTP positivo")
	}

	tracked := newRequestTracker(handler)
	server := &http.Server{
		Handler:           tracked,
		ReadTimeout:       15 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- server.Serve(listener)
	}()

	select {
	case err := <-serveResult:
		return stopAndDrain(server, tracked, serveResult, err, true, timeout)
	case <-ctx.Done():
		return stopAndDrain(server, tracked, serveResult, nil, false, timeout)
	}
}

func stopAndDrain(server *http.Server, tracked *requestTracker, serveResult <-chan error, serveErr error, serveFinished bool, timeout time.Duration) error {
	tracked.stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	shutdownErr := server.Shutdown(shutdownCtx)
	cancel()
	var closeErr error
	if shutdownErr != nil {
		closeErr = server.Close()
	}
	if !serveFinished {
		serveErr = <-serveResult
	}
	tracked.wait()
	var result []error
	if shutdownErr != nil {
		result = append(result, fmt.Errorf("no se pudo cerrar el servidor HTTP de forma gradual: %w", shutdownErr))
	}
	if closeErr != nil {
		result = append(result, fmt.Errorf("no se pudo cerrar el servidor HTTP: %w", closeErr))
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		result = append(result, fmt.Errorf("error al servir HTTP: %w", serveErr))
	}
	return errors.Join(result...)
}

type requestTracker struct {
	mu      sync.Mutex
	cond    *sync.Cond
	handler http.Handler
	active  int
	stopped bool
}

func newRequestTracker(handler http.Handler) *requestTracker {
	tracker := &requestTracker{handler: handler}
	tracker.cond = sync.NewCond(&tracker.mu)
	return tracker
}

func (tracker *requestTracker) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	tracker.mu.Lock()
	if tracker.stopped {
		tracker.mu.Unlock()
		http.Error(w, "servidor en cierre", http.StatusServiceUnavailable)
		return
	}
	tracker.active++
	tracker.mu.Unlock()
	defer func() {
		tracker.mu.Lock()
		tracker.active--
		if tracker.active == 0 {
			tracker.cond.Broadcast()
		}
		tracker.mu.Unlock()
	}()
	tracker.handler.ServeHTTP(w, request)
}

func (tracker *requestTracker) stop() {
	tracker.mu.Lock()
	tracker.stopped = true
	tracker.mu.Unlock()
}

func (tracker *requestTracker) wait() {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	for tracker.active > 0 {
		tracker.cond.Wait()
	}
}

// ServeTLS serves the supplied handler only through a validated TLS listener.
// It never creates or falls back to a plaintext listener.
func ServeTLS(ctx context.Context, listener net.Listener, handler http.Handler, config *tls.Config) error {
	if err := validateTLSConfig(config); err != nil {
		return err
	}
	if listener == nil {
		return errors.New("se requiere un listener HTTPS")
	}
	return Serve(ctx, tls.NewListener(listener, config.Clone()), handler)
}

func validateTLSConfig(config *tls.Config) error {
	if config == nil || config.MinVersion < tls.VersionTLS12 || config.MinVersion > tls.VersionTLS13 ||
		(config.MaxVersion != 0 && (config.MaxVersion < config.MinVersion || config.MaxVersion > tls.VersionTLS13)) ||
		config.ClientAuth != tls.NoClientCert || config.GetCertificate != nil || config.GetConfigForClient != nil ||
		config.InsecureSkipVerify || config.Renegotiation != tls.RenegotiateNever ||
		len(config.Certificates) != 1 || len(config.CipherSuites) != 0 || len(config.CurvePreferences) != 0 {
		return ErrInvalidTLSConfig
	}
	for _, protocol := range config.NextProtos {
		if protocol != "http/1.1" {
			return ErrInvalidTLSConfig
		}
	}
	certificate := config.Certificates[0]
	if len(certificate.Certificate) != 1 || len(certificate.Certificate[0]) == 0 {
		return ErrInvalidTLSConfig
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	now := time.Now().UTC()
	if err != nil || !leaf.BasicConstraintsValid || leaf.IsCA || leaf.Subject.CommonName != "" ||
		leaf.KeyUsage != x509.KeyUsageDigitalSignature || !hasServerAuth(leaf.ExtKeyUsage) ||
		len(leaf.DNSNames)+len(leaf.IPAddresses) == 0 ||
		!now.Before(leaf.NotAfter) || now.Before(leaf.NotBefore) ||
		leaf.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		return ErrInvalidTLSConfig
	}
	publicKey, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || publicKey.Curve != elliptic.P256() || publicKey.X == nil || publicKey.Y == nil || !publicKey.Curve.IsOnCurve(publicKey.X, publicKey.Y) {
		return ErrInvalidTLSConfig
	}
	privateKey, ok := certificate.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || privateKey == nil || privateKey.Curve != elliptic.P256() || privateKey.D == nil ||
		privateKey.D.Sign() <= 0 || privateKey.D.Cmp(privateKey.Curve.Params().N) >= 0 ||
		privateKey.X == nil || privateKey.Y == nil || !privateKey.Curve.IsOnCurve(privateKey.X, privateKey.Y) ||
		privateKey.X.Cmp(publicKey.X) != 0 || privateKey.Y.Cmp(publicKey.Y) != 0 {
		return ErrInvalidTLSConfig
	}
	derivedX, derivedY := privateKey.Curve.ScalarBaseMult(privateKey.D.Bytes())
	if derivedX == nil || derivedY == nil || derivedX.Cmp(privateKey.X) != 0 || derivedY.Cmp(privateKey.Y) != 0 {
		return ErrInvalidTLSConfig
	}
	if certificate.Leaf != nil && !bytes.Equal(certificate.Leaf.Raw, leaf.Raw) {
		return ErrInvalidTLSConfig
	}
	return nil
}

func hasServerAuth(usages []x509.ExtKeyUsage) bool {
	if len(usages) != 1 {
		return false
	}
	return usages[0] == x509.ExtKeyUsageServerAuth
}
