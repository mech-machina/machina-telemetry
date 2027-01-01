package obs

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
)

const (
	keyOperation = "operation"
	keyOutcome   = "outcome"
	keyErrorType = "error.type"

	otherErrorType = "_OTHER"
)

type outcome string

const (
	outcomeOK       outcome = "ok"
	outcomeError    outcome = "error"
	outcomeTimeout  outcome = "timeout"
	outcomeCanceled outcome = "canceled"
)

func outcomeOf(err error) outcome {
	var timeout interface{ Timeout() bool }
	switch {
	case err == nil:
		return outcomeOK
	case errors.Is(err, context.Canceled):
		return outcomeCanceled
	case errors.As(err, &timeout) && timeout.Timeout():
		return outcomeTimeout
	}
	return outcomeError
}

// errorType is the bounded class of a failure: the outcome when that says enough, else the Go type
// of the innermost error.
func errorType(o outcome, err error) string {
	if o != outcomeError {
		return string(o)
	}
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	switch name := fmt.Sprintf("%T", err); name {
	case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		return otherErrorType
	default:
		return name
	}
}

// resultAttrs are the outcome attributes of a metric; success has no error.type.
func resultAttrs(o outcome, class string) []attribute.KeyValue {
	kvs := []attribute.KeyValue{attribute.String(keyOutcome, string(o))}
	if o != outcomeOK {
		kvs = append(kvs, attribute.String(keyErrorType, class))
	}
	return kvs
}
