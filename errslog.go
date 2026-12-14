package errslog

import (
	"log/slog"
)

// New returns an error with the given message and attributes, and no cause. Its Error text is
// message. The attributes are converted as described by [slog.Logger.Log], and may include
// attributes marked with [Promote].
func New(message string, args ...any) error {
	attrs := argsToAttrSlice(args)

	return &contextualError{
		message:  message,
		attrs:    attrs,
		promoted: unwrapPromoted(attrs),
	}
}

// Wrap returns an error that adds a message and attributes to err. The attributes are converted as
// described by [slog.Logger.Log], and may include attributes marked with [Promote]. Wrap returns
// nil when err is nil.
func Wrap(err error, message string, args ...any) error {
	if err == nil {
		return nil
	}

	attrs := argsToAttrSlice(args)

	return &contextualError{
		cause:    err,
		message:  message,
		attrs:    attrs,
		promoted: unwrapPromoted(attrs),
	}
}

// With returns an error that adds attributes to err without changing its message. The attributes
// are converted as described by [slog.Logger.Log], and may include attributes marked with
// [Promote]. With returns nil when err is nil.
func With(err error, args ...any) error {
	return Wrap(err, "", args...)
}

// Promote returns an attribute for [New], [Wrap] or [With] that is also logged in the "fields" of
// the whole error, as well as in the fields of the error it's attached to. Unlike the fields of
// each error in the tree, it has the same path however deeply the error is wrapped, so it can be
// searched, grouped and alerted on.
//
// Anywhere else, the attribute is logged as if it had been made with slog.Any, so an error in it is
// still rendered by [NewHandler], or in the fields of an error.
func Promote(key string, value any) slog.Attr {
	return slog.Any(key, promoted{value: slog.AnyValue(value)})
}

// promoted marks a promoted attribute's value. It implements slog.LogValuer, so the attribute is
// logged as its value if it's used anywhere other than with New, Wrap or With.
type promoted struct {
	value slog.Value
}

func (p promoted) LogValue() slog.Value {
	return p.value
}

// unwrapPromoted replaces the values of attributes marked with Promote with their actual values,
// and returns those attributes. Promote always makes a LogValuer, and checking the kind first
// avoids boxing other values.
func unwrapPromoted(attrs []slog.Attr) []slog.Attr {
	var marked []slog.Attr
	for index, attr := range attrs {
		if attr.Value.Kind() != slog.KindLogValuer {
			continue
		}
		if p, ok := attr.Value.Any().(promoted); ok {
			attrs[index].Value = p.value
			marked = append(marked, attrs[index])
		}
	}

	return marked
}

type contextualError struct {
	cause    error
	message  string
	attrs    []slog.Attr
	promoted []slog.Attr
}

func (e *contextualError) Error() string {
	if e.cause == nil {
		return e.message
	}
	if e.message == "" {
		return safeError(e.cause)
	}

	return e.message + ": " + safeError(e.cause)
}

func (e *contextualError) Unwrap() error {
	return e.cause
}

func (e *contextualError) LogAttrs() []slog.Attr {
	return e.attrs
}

func (e *contextualError) LogPromotedAttrs() []slog.Attr {
	return e.promoted
}

func (e *contextualError) LogMessage() string {
	return e.message
}

func argsToAttrSlice(args []any) []slog.Attr {
	return slog.Group("", args...).Value.Group()
}
