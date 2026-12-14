package domain

import (
	"errors"
	"fmt"
)

// ErrorKind categorizes domain failures for HTTP and service mapping.
type ErrorKind uint8

const (
	ErrKindInvalidInput ErrorKind = iota + 1
	ErrKindForbidden
	ErrKindNotFound
	ErrKindParse
	ErrKindIndex
	ErrKindStorage
	ErrKindInternal
)

// Sentinel errors for errors.Is branching.
var (
	ErrInvalidInput = errors.New("invalid input")
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = errors.New("not found")
	ErrParse        = errors.New("parse error")
	ErrIndex        = errors.New("index error")
	ErrStorage      = errors.New("storage error")
	ErrInternal     = errors.New("internal error")
)

// Error carries a typed domain error kind, human message, and optional wrapped cause.
type Error struct {
	Kind    ErrorKind
	Message string
	Cause   error
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}

// Unwrap returns the underlying cause or sentinel for errors.Is matching.
func (e *Error) Unwrap() []error {
	sentinel := sentinelFor(e.Kind)
	if e.Cause != nil {
		return []error{sentinel, e.Cause}
	}
	return []error{sentinel}
}

// Code returns the snake_case API error code matching dok3search.
func (e *Error) Code() string {
	switch e.Kind {
	case ErrKindInvalidInput:
		return "invalid_input"
	case ErrKindForbidden:
		return "forbidden"
	case ErrKindNotFound:
		return "not_found"
	case ErrKindParse:
		return "parse_error"
	case ErrKindIndex:
		return "index_error"
	case ErrKindStorage:
		return "storage_error"
	default:
		return "internal_error"
	}
}

func sentinelFor(kind ErrorKind) error {
	switch kind {
	case ErrKindInvalidInput:
		return ErrInvalidInput
	case ErrKindForbidden:
		return ErrForbidden
	case ErrKindNotFound:
		return ErrNotFound
	case ErrKindParse:
		return ErrParse
	case ErrKindIndex:
		return ErrIndex
	case ErrKindStorage:
		return ErrStorage
	default:
		return ErrInternal
	}
}

// NewError constructs a domain error of the given kind.
func NewError(kind ErrorKind, message string) error {
	return &Error{Kind: kind, Message: message}
}

// WrapError wraps cause into a domain error of the given kind.
func WrapError(kind ErrorKind, message string, cause error) error {
	return &Error{Kind: kind, Message: message, Cause: cause}
}
