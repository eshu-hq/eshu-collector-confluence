// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
)

// sdkTimeoutError mimics http.Client.Timeout: a net.Error with Timeout() true
// that also matches context.DeadlineExceeded.
type sdkTimeoutError struct{}

func (sdkTimeoutError) Error() string        { return "context deadline exceeded (Client.Timeout exceeded)" }
func (sdkTimeoutError) Timeout() bool        { return true }
func (sdkTimeoutError) Temporary() bool      { return true }
func (sdkTimeoutError) Is(target error) bool { return target == context.DeadlineExceeded }

func opError(errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", errno)}
}

// TestSDKParseBaseURLKeepsTheCopiedHelperContract pins the shared
// transport.ParseBaseURL to the decisions the copied internal/httpx made, and
// proves no failure echoes the credential.
func TestSDKParseBaseURLKeepsTheCopiedHelperContract(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		raw            string
		wantErr        string
		wantInvalidURL bool
	}{
		"https host":                {raw: "https://confluence.example.invalid/wiki/"},
		"no scheme":                 {raw: "confluence.example.invalid", wantErr: "must include scheme and host"},
		"no host":                   {raw: "https://", wantErr: "must include scheme and host"},
		"userinfo":                  {raw: "https://user:SUPERSECRET@confluence.example.invalid", wantErr: "must not include credentials"},
		"unparseable":               {raw: "https://confluence.example.invalid:bad port", wantErr: "malformed URL", wantInvalidURL: true},
		"unparseable with userinfo": {raw: "https://user:SUPERSECRET@bad host/", wantErr: "malformed URL", wantInvalidURL: true},
		"unparseable port userinfo": {raw: "https://user:SUPERSECRET@confluence.example.invalid:bad port", wantErr: "malformed URL", wantInvalidURL: true},
		"ftp":                       {raw: "ftp://confluence.example.invalid", wantErr: "must use http or https"},
		"ftp with userinfo":         {raw: "ftp://user:SUPERSECRET@confluence.example.invalid", wantErr: "must use http or https"},
	}
	for name, tc := range cases {
		base, err := transport.ParseBaseURL("confluence", tc.raw)
		if tc.wantErr == "" {
			if err != nil || base == nil {
				t.Errorf("%s: ParseBaseURL() = %v, %v, want success", name, base, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: ParseBaseURL() error = %v, want containing %q", name, err, tc.wantErr)
			continue
		}
		if tc.wantInvalidURL && !errors.Is(err, transport.ErrInvalidBaseURL) {
			t.Errorf("%s: error = %v, want ErrInvalidBaseURL on the chain", name, err)
		}
		if strings.Contains(err.Error(), "user") || strings.Contains(err.Error(), "SUPERSECRET") {
			t.Errorf("%s: error %q leaked the credential", name, err)
		}
	}
}

// TestSDKRetryAfterAndClientDefaults pins Retry-After parsing (seconds, HTTP
// date, elapsed, malformed) and the default client timeout.
func TestSDKRetryAfterAndClientDefaults(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	httpDate := func(offset time.Duration) string { return now.Add(offset).Format("Mon, 02 Jan 2006 15:04:05 GMT") }
	for raw, want := range map[string]time.Duration{
		"":                         0,
		"7":                        7 * time.Second,
		" 30 ":                     30 * time.Second,
		"0":                        0,
		"-4":                       0,
		"soon":                     0,
		httpDate(90 * time.Second): 90 * time.Second,
		httpDate(-time.Minute):     0,
	} {
		if got := transport.ParseRetryAfter(raw, now); got != want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", raw, got, want)
		}
	}
	if got := transport.ParseRetryAfter("999999999", now); got != transport.MaxRetryAfter {
		t.Errorf("ParseRetryAfter(huge) = %v, want the %v clamp", got, transport.MaxRetryAfter)
	}
	if got := transport.DefaultHTTPClient(0).Timeout; got != defaultHTTPTimeout {
		t.Errorf("DefaultHTTPClient(0).Timeout = %v, want %v", got, defaultHTTPTimeout)
	}
	if got := transport.DefaultHTTPClient(time.Second).Timeout; got != time.Second {
		t.Errorf("DefaultHTTPClient(1s).Timeout = %v, want 1s", got)
	}
}

// TestSDKTransientTransportClassification pins which connection-level errors
// the client retries. A bare io.EOF from a decoder is a content problem, not a
// dropped connection; parent cancellation is never retried.
func TestSDKTransientTransportClassification(t *testing.T) {
	t.Parallel()

	reset := &url.Error{Op: "Get", URL: "https://example.test/x", Err: opError(syscall.ECONNRESET)}
	cases := map[string]struct {
		err  error
		want bool
	}{
		"nil":                        {nil, false},
		"reset through url.Error":    {reset, true},
		"wrapped reset":              {fmt.Errorf("get page: %w", reset), true},
		"refused":                    {syscall.ECONNREFUSED, true},
		"broken pipe":                {syscall.EPIPE, true},
		"unexpected EOF":             {fmt.Errorf("decode: %w", io.ErrUnexpectedEOF), true},
		"closed before response":     {&url.Error{Op: "Get", Err: io.EOF}, true},
		"dns timeout":                {&net.DNSError{IsTimeout: true}, true},
		"dns temporary":              {&net.DNSError{IsTemporary: true}, true},
		"per-request client timeout": {&url.Error{Op: "Get", URL: "https://example.test", Err: sdkTimeoutError{}}, true},
		"plain error":                {errors.New("boom"), false},
		"unknown certificate":        {x509.UnknownAuthorityError{}, false},
		"dns not found":              {&net.DNSError{IsNotFound: true}, false},
		"context canceled":           {context.Canceled, false},
		"reset joined with cancel":   {errors.Join(reset, context.Canceled), false},
		"bare EOF from decoder":      {io.EOF, false},
		"wrapped bare EOF":           {fmt.Errorf("decode: %w", io.EOF), false},
	}
	for name, tc := range cases {
		if got := transport.IsTransientTransportError(context.Background(), tc.err); got != tc.want {
			t.Errorf("%s: IsTransientTransportError() = %v, want %v", name, got, tc.want)
		}
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if transport.IsTransientTransportError(cancelled, opError(syscall.ECONNRESET)) {
		t.Error("a cancelled parent context must never classify as transient")
	}
}

// TestSDKTransportFailureClass pins the bounded, host-free class names.
func TestSDKTransportFailureClass(t *testing.T) {
	t.Parallel()

	wrap := func(errno syscall.Errno) error {
		return &url.Error{Op: "Get", URL: "https://secret.internal.example/x", Err: opError(errno)}
	}
	cases := map[string]struct {
		err  error
		want string
	}{
		"refused":                {wrap(syscall.ECONNREFUSED), "refused"},
		"reset":                  {wrap(syscall.ECONNRESET), "reset"},
		"aborted":                {wrap(syscall.ECONNABORTED), "reset"},
		"broken pipe":            {wrap(syscall.EPIPE), "reset"},
		"host unreachable":       {wrap(syscall.EHOSTUNREACH), "unreachable"},
		"net unreachable":        {wrap(syscall.ENETUNREACH), "unreachable"},
		"etimedout":              {wrap(syscall.ETIMEDOUT), "timeout"},
		"client timeout":         {&url.Error{Op: "Get", Err: sdkTimeoutError{}}, "timeout"},
		"dns":                    {&net.DNSError{IsTemporary: true}, "dns"},
		"unexpected eof":         {fmt.Errorf("x: %w", io.ErrUnexpectedEOF), "eof"},
		"closed before response": {&url.Error{Op: "Get", Err: io.EOF}, "eof"},
		"unknown":                {errors.New("boom"), "other"},
		"nil":                    {nil, "other"},
	}
	for name, tc := range cases {
		got := transport.TransportFailureClass(tc.err)
		if got != tc.want {
			t.Errorf("%s: TransportFailureClass() = %q, want %q", name, got, tc.want)
		}
		if strings.Contains(got, "secret") {
			t.Errorf("%s: class %q leaks the host", name, got)
		}
	}
}
