package errslog

import (
	"context"
	"log/slog"
	"slices"
)

type handler struct {
	next slog.Handler
}

// NewHandler returns a handler that renders error-valued attributes using Value. NewHandler panics
// when next is nil.
func NewHandler(next slog.Handler) slog.Handler {
	if next == nil {
		panic("errslog: nil handler")
	}

	return &handler{next: next}
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, record slog.Record) error {
	if !recordHasError(record) {
		return h.next.Handle(ctx, record)
	}

	converted := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		converted.AddAttrs(convertErrors(attr))
		return true
	})

	return h.next.Handle(ctx, converted)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	// attrs belongs to the caller, e.g. slog.MultiHandler passes the same slice to every handler,
	// so it's copied rather than converted in place.
	if slices.ContainsFunc(attrs, attrHasError) {
		converted := make([]slog.Attr, len(attrs))
		for index, attr := range attrs {
			converted[index] = convertErrors(attr)
		}
		attrs = converted
	}

	return &handler{next: h.next.WithAttrs(attrs)}
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	return &handler{next: h.next.WithGroup(name)}
}

func recordHasError(record slog.Record) bool {
	var found bool
	record.Attrs(func(attr slog.Attr) bool {
		found = attrHasError(attr)
		return !found
	})

	return found
}

// attrHasError reports whether attr is, or is a group containing, an error, including an error
// marked with Promote. Only values of kind Any or LogValuer can hold an error, and checking the
// kind first avoids boxing other values.
func attrHasError(attr slog.Attr) bool {
	switch attr.Value.Kind() {
	case slog.KindAny, slog.KindLogValuer:
		switch value := attr.Value.Any().(type) {
		case error:
			return true
		case promoted:
			return attrHasError(slog.Attr{Value: value.value})
		default:
			return false
		}
	case slog.KindGroup:
		return slices.ContainsFunc(attr.Value.Group(), attrHasError)
	default:
		return false
	}
}

func convertErrors(attr slog.Attr) slog.Attr {
	return mapErrors(attr, Value)
}

// mapErrors returns attr with every error value in it, including those inside groups or marked
// with Promote, replaced with the value returned by render. Groups are copied rather than changed
// in place. The Promote marker is dropped, as it only means something to New, Wrap and With.
func mapErrors(attr slog.Attr, render func(error) slog.Value) slog.Attr {
	switch attr.Value.Kind() {
	case slog.KindAny, slog.KindLogValuer:
		switch value := attr.Value.Any().(type) {
		case error:
			attr.Value = render(value)
		case promoted:
			attr.Value = mapErrors(slog.Attr{Value: value.value}, render).Value
		}
		return attr
	case slog.KindGroup:
		attrs := attr.Value.Group()
		converted := make([]slog.Attr, len(attrs))
		for index := range attrs {
			converted[index] = mapErrors(attrs[index], render)
		}

		attr.Value = slog.GroupValue(converted...)
		return attr
	default:
		return attr
	}
}
