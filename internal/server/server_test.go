package server

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestServeGracefulShutdownWaitsForActiveRequest(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseRequest) })
	}
	defer release()

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(requestStarted)
		<-releaseRequest
		_, _ = io.WriteString(w, "finished")
	})
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- Serve(ctx, listener, handler)
	}()

	type responseResult struct {
		status int
		body   string
		err    error
	}
	responseDone := make(chan responseResult, 1)
	client := &http.Client{Timeout: 4 * time.Second}
	go func() {
		response, err := client.Get("http://" + listener.Addr().String())
		if err != nil {
			responseDone <- responseResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		responseDone <- responseResult{status: response.StatusCode, body: string(body), err: err}
	}()

	select {
	case <-requestStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("request handler did not start")
	}

	// Keep an active request in flight while shutdown begins.
	cancel()
	select {
	case err := <-serveResult:
		t.Fatalf("server returned before active request finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case result := <-responseDone:
		if result.err != nil {
			t.Fatalf("request: %v", result.err)
		}
		if result.status != http.StatusOK {
			t.Fatalf("status = %d, want %d", result.status, http.StatusOK)
		}
		if result.body != "finished" {
			t.Fatalf("body = %q, want finished", result.body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active request did not finish")
	}

	select {
	case err := <-serveResult:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop after the request finished")
	}
}

func TestServeWaitsForHandlersAfterShutdownDeadline(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRequest) }) }
	defer release()
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- serveWithTimeout(ctx, listener, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			close(requestStarted)
			<-releaseRequest
		}), 10*time.Millisecond)
	}()
	client := &http.Client{Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	go func() {
		response, err := client.Get("http://" + listener.Addr().String())
		if response != nil {
			_ = response.Body.Close()
		}
		_ = err
	}()
	select {
	case <-requestStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("request handler did not start")
	}

	cancel()
	select {
	case err := <-serveResult:
		t.Fatalf("server returned while a handler was still running after forced close: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case err := <-serveResult:
		if err == nil {
			t.Fatal("server did not report that its graceful shutdown deadline expired")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not return after the active handler drained")
	}
}

func TestServeTLSRejectsMissingAndObsoleteConfiguration(t *testing.T) {
	tests := []struct {
		name   string
		config *tls.Config
	}{
		{name: "missing"},
		{name: "missing-certificate", config: &tls.Config{MinVersion: tls.VersionTLS12}},
		{name: "obsolete-minimum", config: &tls.Config{MinVersion: tls.VersionTLS10, Certificates: []tls.Certificate{{}}}},
		{name: "obsolete-maximum", config: &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS10, Certificates: []tls.Certificate{{}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen on test loopback: %v", err)
			}
			defer listener.Close()
			if err := ServeTLS(context.Background(), listener, http.NotFoundHandler(), test.config); !errors.Is(err, ErrInvalidTLSConfig) {
				t.Fatalf("invalid TLS config error = %v; want ErrInvalidTLSConfig", err)
			}
		})
	}
}
