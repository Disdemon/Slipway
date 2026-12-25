package gitsource

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/cenkalti/backoff/v5"
)

const (
	readTries = 3
	// readTime is how long a read may have taken, waiting included, for it to
	// be tried again. A host that hangs is not asked twice.
	readTime = 10 * time.Second
)

// readWait is about how long to wait before a second try; tests shorten it.
var readWait = 500 * time.Millisecond

// passingError is a failure that may be gone a moment later: a connection
// that broke, or a host that is overloaded.
type passingError struct {
	error
	// after is how long the host asks to be left alone, if it says.
	after time.Duration
}

func (e *passingError) Unwrap() error { return e.error }

// again reads something from a git host, and tries again when it fails with
// a passingError. It returns the last try's error.
func again[T any](ctx context.Context, read func() (T, error)) (T, error) {
	wait := backoff.NewExponentialBackOff()
	wait.InitialInterval = readWait
	var last error
	out, err := backoff.Retry(ctx, func() (T, error) {
		var v T
		v, last = read()
		var passing *passingError
		switch {
		case last == nil:
			return v, nil
		case !errors.As(last, &passing):
			return v, backoff.Permanent(last)
		case passing.after > 0:
			return v, &backoff.RetryAfterError{Duration: passing.after}
		}
		return v, last
	}, backoff.WithBackOff(wait), backoff.WithMaxTries(readTries), backoff.WithMaxElapsedTime(readTime))
	if err != nil {
		return out, last
	}
	return out, nil
}

// unreached is a request's error, passing unless the address is wrong or the
// host cannot be trusted.
func unreached(err error) error {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	if errors.As(err, &dns) && dns.IsNotFound || errors.As(err, &cert) {
		return err
	}
	return &passingError{error: err}
}

// refused is the error for an answer other than the one asked for, passing
// when the host says it is busy or broken.
func refused(who string, resp *http.Response) error {
	err := fmt.Errorf("%s answered %s", who, resp.Status)
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &passingError{error: err, after: time.Duration(seconds) * time.Second}
	}
	return err
}
