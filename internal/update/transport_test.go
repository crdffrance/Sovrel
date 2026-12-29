package update

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestReleaseTransportScope(t *testing.T) {
	c := NewClient()
	if runtime.GOOS != "darwin" {
		if c.HTTP.Transport != nil {
			t.Fatal("unexpected override of the system transport")
		}
		return
	}
	base := http.DefaultTransport.(*http.Transport)
	tr, ok := c.HTTP.Transport.(*http.Transport)
	if !ok || tr == base || tr != NewClient().HTTP.Transport || tr.TLSHandshakeTimeout != 25*time.Second || base.TLSHandshakeTimeout != 10*time.Second {
		t.Fatal("wrong TLS timeout or pool scope")
	}
	if tr.Proxy == nil || tr.ForceAttemptHTTP2 != base.ForceAttemptHTTP2 || tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("unexpected transport policy")
	}
}

func TestMacSlowReleaseHandshake(t *testing.T) {
	if runtime.GOOS != "darwin" || testing.Short() {
		t.Skip("full macOS handshake test")
	}
	var attempts atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	server.TLS = &tls.Config{GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		if attempts.Add(1) == 1 {
			select {
			case <-time.After(11 * time.Second):
			case <-info.Context().Done():
				return nil, info.Context().Err()
			}
		}
		return nil, nil
	}}
	server.StartTLS()
	defer server.Close()
	c := NewClient()
	tr := c.HTTP.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	c.HTTP.Transport = tr
	defer tr.CloseIdleConnections()
	c.wait = func(context.Context, time.Duration) error { return errors.New("slow handshake required a retry") }
	data, err := c.fetch(t.Context(), server.URL, 32)
	if err != nil || string(data) != "ok" || attempts.Load() != 1 {
		t.Fatalf("requests=%d data=%q err=%v", attempts.Load(), data, err)
	}
}

func TestReleaseHandshakeTrustAndCancellation(t *testing.T) {
	for _, cancelEarly := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("untrusted request reached handler") }))
		server.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			if cancelEarly {
				cancel()
			}
			return nil, nil
		}}
		server.StartTLS()
		c := NewClient()
		c.wait = func(context.Context, time.Duration) error {
			t.Error("retried certificate failure or cancellation")
			return context.Canceled
		}
		_, err := c.fetch(ctx, server.URL, 32)
		server.Close()
		cancel()
		var untrusted *tls.CertificateVerificationError
		if (cancelEarly && !errors.Is(err, context.Canceled)) || (!cancelEarly && !errors.As(err, &untrusted)) {
			t.Fatalf("cancel=%v got %v", cancelEarly, err)
		}
	}
}

func TestReleaseConnectionResetRetry(t *testing.T) {
	c := NewClient()
	attempts := 0
	c.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return nil, syscall.ECONNRESET
		}
		return retryResponse(http.StatusOK, "ok"), nil
	})
	c.wait = func(context.Context, time.Duration) error { return nil }
	body, err := c.fetch(t.Context(), "https://example.test/asset", 32)
	if err != nil || string(body) != "ok" || attempts != 2 {
		t.Fatal(attempts, err)
	}
}
