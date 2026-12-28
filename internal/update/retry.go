package update

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Retry only idempotent reads, never a signature failure, a local write,
// a preflight hook or the executable swap itself.
var (
	ErrRateLimit      = errors.New("release provider rate limited update checks")
	ErrReleaseNetwork = errors.New("release service temporarily unavailable")
	ErrVerification   = errors.New("release verification failed")
)

type readFailure struct{ error }

func (r *readFailure) Unwrap() error { return r.error }

func transientRead(err error) bool {
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &cert) || errors.As(err, &unknown) || errors.As(err, &host) || errors.As(err, &invalid) || errors.Is(err, context.Canceled) {
		return false
	}
	var n net.Error
	var dns *net.DNSError
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.As(err, &n) && n.Timeout() || errors.As(err, &dns) && dns.Temporary()
}

const maxPause = 30 * time.Second

func serverDelay(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if t, e := http.ParseTime(v); e == nil {
		return max(0, t.Sub(now))
	}
	if v != "" {
		seconds, e := strconv.ParseUint(v, 10, 64)
		if e != nil || seconds > 30 {
			return maxPause + 1
		}
		return time.Duration(seconds) * time.Second
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if reset, e := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); e == nil && reset > 0 {
			if reset > now.Unix()+30 {
				return maxPause + 1
			}
			return max(0, time.Unix(reset, 0).Sub(now))
		}
		return maxPause + 1
	}
	return 0
}

func (c *Client) get(ctx context.Context, address, accept string, limit int64, read func(*http.Response) error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, err := c.HTTP.Do(req)
		var delay time.Duration
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !transientRead(err) {
				return networkError(err)
			}
			err = fmt.Errorf("%w: %w", ErrReleaseNetwork, err)
		} else {
			code := resp.StatusCode
			switch {
			case code == http.StatusOK:
				if resp.ContentLength > limit {
					resp.Body.Close()
					return errors.New("update content exceeds its size limit")
				}
				err = read(resp)
				resp.Body.Close()
				var body *readFailure
				if err == nil || !errors.As(err, &body) || !transientRead(err) {
					return err
				}
				err = fmt.Errorf("%w: %w", ErrReleaseNetwork, err)
			default:
				resp.Body.Close()
				cause := ErrReleaseNetwork
				switch {
				case code == 429 || code == 403 && (resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""):
					cause = ErrRateLimit
				case code == 408 || code == 500 || code == 502 || code == 503 || code == 504:
				default:
					return fmt.Errorf("update server returned HTTP %d", code)
				}
				err = fmt.Errorf("%w (HTTP %d)", cause, code)
				delay = serverDelay(resp.Header, time.Now())
			}
		}
		if attempt >= 3 || delay > maxPause {
			return err
		}
		pause := max(delay, (time.Second<<attempt)) + rand.N(250*time.Millisecond)
		if c.wait != nil {
			if e := c.wait(ctx, pause); e != nil {
				return e
			}
		} else {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pause):
			}
		}
	}
}
