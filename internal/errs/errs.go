// Package errs is the CLI's single error taxonomy: every failure has a kind,
// and the kind alone decides the process exit code.
package errs

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// Kind is a stable, client-side class of failure. Server-specific codes are
// kept separately (APIError.Code), so adding one on the server never changes
// an exit code by accident.
type Kind string

const (
	General                Kind = "INTERNAL_ERROR"
	InvalidArgument        Kind = "INVALID_ARGUMENT"
	Unauthenticated        Kind = "UNAUTHENTICATED"
	PermissionDenied       Kind = "PERMISSION_DENIED"
	NotFound               Kind = "NOT_FOUND"
	Conflict               Kind = "CONFLICT"
	RateLimited            Kind = "RATE_LIMITED"
	Network                Kind = "NETWORK_ERROR"
	Timeout                Kind = "TIMEOUT"
	Upstream               Kind = "UPSTREAM_ERROR"
	IntegrationUnavailable Kind = "INTEGRATION_UNAVAILABLE"
	PlanLimit              Kind = "PLAN_LIMIT_EXCEEDED"
	Unhealthy              Kind = "HEALTH_CHECK_FAILED"
	Unsupported            Kind = "UNSUPPORTED_BY_SERVER"
	Interrupted            Kind = "INTERRUPTED"
)

var exitCodes = map[Kind]int{
	General: 1, Upstream: 1, Unsupported: 1,
	InvalidArgument: 2, Unauthenticated: 3, PermissionDenied: 4, NotFound: 5,
	Conflict: 6, RateLimited: 7, Network: 8, Timeout: 9,
	IntegrationUnavailable: 10, PlanLimit: 11, Unhealthy: 12, Interrupted: 130,
}

// Error is a client-side failure with an explicit kind.
type Error struct {
	Kind Kind
	// Code is a stable snake_case id, in the style of the platform's codes.
	Code string
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) ErrorKind() Kind { return e.Kind }

// JSONFields adds the code to the structured error.
func (e *Error) JSONFields() map[string]any {
	if e.Code == "" {
		return nil
	}
	return map[string]any{"code": e.Code}
}

// New builds an Error from a format string. %w is supported.
func New(kind Kind, code, format string, args ...any) *Error {
	return &Error{Kind: kind, Code: code, Err: fmt.Errorf(format, args...)}
}

// Usage is an invalid command line.
func Usage(format string, args ...any) *Error {
	return New(InvalidArgument, "invalid_argument", format, args...)
}

// Wrap gives err a kind and keeps it in the chain.
func Wrap(kind Kind, code string, err error) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: kind, Code: code, Err: err}
}

type kinded interface{ ErrorKind() Kind }

// KindOf classifies any error.
func KindOf(err error) Kind {
	var k kinded
	if errors.As(err, &k) {
		return k.ErrorKind()
	}
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return Interrupted
	case errors.Is(err, context.DeadlineExceeded):
		return Timeout
	case errors.As(err, &netErr) && netErr.Timeout():
		return Timeout
	}
	return General
}

// ExitCode maps an error to the process exit code.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	if c, ok := exitCodes[KindOf(err)]; ok {
		return c
	}
	return 1
}

// Retryable reports whether repeating the same command may succeed.
func Retryable(err error) bool {
	switch KindOf(err) {
	case RateLimited, Network, Timeout, Upstream, IntegrationUnavailable:
		return true
	}
	return false
}
