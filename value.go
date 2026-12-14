package errslog

import (
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

const (
	maxDepth = 64

	// tooDeepMessage replaces the Error text of an error at the depth limit whose causes go too
	// deep to be checked for opaque errors, and is logged instead of errors in fields beyond the
	// field limits.
	tooDeepMessage = "<redacted: too deep>"

	// An error's fields can contain errors whose fields contain errors, and so on, possibly the
	// same error again, so how many are rendered is limited.
	maxFieldNesting = 8
	maxFieldErrors  = 256
)

// MessageError is implemented by errors that provide their own message when logged, instead of
// using Error. LogMessage may return an empty string to log no message at all. Errors returned by
// New, Wrap and With implement MessageError.
type MessageError interface {
	error
	LogMessage() string
}

// AttrsError is implemented by errors that provide structured fields when logged. Errors returned
// by New, Wrap and With implement AttrsError.
type AttrsError interface {
	error
	LogAttrs() []slog.Attr
}

// PromotedAttrsError is implemented by errors with fields that should also be logged in the
// "fields" of the whole error, so they have the same path however deeply the error is wrapped.
// They should also be returned by LogAttrs, if the error implements AttrsError, so the error's own
// fields stay complete. Errors returned by New, Wrap and With implement PromotedAttrsError,
// returning the attributes marked with Promote.
//
// Because Go interfaces are satisfied implicitly, other packages can implement PromotedAttrsError
// without importing errslog.
type PromotedAttrsError interface {
	error
	LogPromotedAttrs() []slog.Attr
}

// OpaqueError is implemented by errors that should not have their wrapped errors logged, e.g.
// because a wrapped error may contain sensitive information. When LogOpaque returns true, the
// error itself is still logged, but its causes are not. Wrapped errors remain available through
// errors.Is and errors.As as usual.
//
// The causes' text is only cut out of the error's own Error text where it follows the usual
// conventions: at the end after ": " (as with fmt.Errorf("...: %w", err)), as the whole text, or,
// for errors that wrap several errors, as the whole text with the causes separated by newlines (as
// with errors.Join). Anything else is logged as is, so an opaque error whose Error text includes
// its causes' text in some other way leaks it; such an error shouldn't include its causes' text.
//
// Errors that wrap an opaque error don't have to follow those conventions. Wherever errslog logs
// the Error text of an error that wraps it (e.g. fmt.Errorf("%w: %w", ErrConfig, err), or an error
// at the depth limit), the opaque error's Error text is replaced with its own logged message. This
// relies on the wrapping errors including that text unchanged, as fmt.Errorf and errors.Join do,
// so an error that changes it, e.g. by quoting it, still leaks it. Messages returned by LogMessage
// are logged as they are.
//
// Because Go interfaces are satisfied implicitly, other packages can implement OpaqueError without
// importing errslog.
type OpaqueError interface {
	error
	LogOpaque() bool
}

type singleUnwrapper interface {
	Unwrap() error
}

type multiUnwrapper interface {
	Unwrap() []error
}

// Attr returns an attribute with the key "error" and a [Value] for err. Attr returns an empty
// attribute, which slog drops, when err is nil.
func Attr(err error) slog.Attr {
	if err == nil {
		return slog.Attr{}
	}

	return slog.Attr{Key: "error", Value: Value(err)}
}

// Value returns a slog value that renders err and its wrapped errors when it's resolved, so
// nothing is rendered for records that aren't handled. It renders them as a group of:
//
//   - "message": the whole error's message on one line, built from the message of every error in
//     the tree. Errors that wrap several errors (e.g. with errors.Join) have their causes separated
//     by "; ", in brackets if anything else is part of the message.
//   - "fields": the promoted fields (see Promote and PromotedAttrsError) of every error in the
//     tree. When several errors promote the same key, the outermost wins, and causes are visited
//     in order. Left out if nothing is promoted.
//   - "tree": each error's own message and fields, with its causes under "cause", or under
//     "causes", indexed by position, for errors that wrap several errors.
//
// Errors in fields, including promoted fields and errors inside groups, are rendered the same way.
// Errors nested in each other's fields are rendered 8 levels deep, and at most 256 of them for
// each Value. Beyond that, they're logged with the message "<redacted: too deep>".
//
// Only 64 levels of causes are rendered. An error 64 levels below err is marked with a "truncated"
// field set to true instead of having its causes rendered, and its message includes its causes'
// text, with opaque errors' text replaced as described by OpaqueError: it's its whole Error text,
// or, if it implements MessageError, its LogMessage followed by its causes' Error text. If its
// causes go more than 64 levels deeper still, they can't all be checked for opaque errors, so
// their text is logged as "<redacted: too deep>" instead, and so is the whole Error text of an
// error that doesn't implement MessageError, in its own message and in those of its wrappers.
//
// When err is nil, Value returns slog.AnyValue(nil).
func Value(err error) slog.Value {
	if err == nil {
		return slog.AnyValue(nil)
	}

	return slog.AnyValue(logValue{err: err})
}

type logValue struct {
	err error
}

func (v logValue) LogValue() slog.Value {
	fieldErrorsLeft := maxFieldErrors
	r := renderer{fieldErrorsLeft: &fieldErrorsLeft}

	return r.value(v.err)
}

// renderer renders an error tree, collecting promoted fields along the way.
type renderer struct {
	promoted []slog.Attr
	seen     map[string]struct{}
	// hidden holds the Error text of the errors found so far whose Error text isn't logged in
	// full, as it must also be replaced in the Error text of the errors that wrap them.
	hidden []hiddenText
	// fieldNesting is how many errors' fields the error being rendered is nested in.
	fieldNesting int
	// fieldErrorsLeft is shared with the renderers of errors in fields.
	fieldErrorsLeft *int
}

// value returns the whole group logged for err.
func (r *renderer) value(err error) slog.Value {
	tree, text := r.render(err, 0)

	attrs := make([]slog.Attr, 0, 3)
	attrs = append(attrs, slog.String("message", text.message))
	if len(r.promoted) > 0 {
		attrs = append(attrs, slog.Attr{
			Key:   "fields",
			Value: slog.GroupValue(r.renderFields(r.promoted)...),
		})
	}
	attrs = append(attrs, slog.Attr{Key: "tree", Value: tree})

	return slog.GroupValue(attrs...)
}

// renderFields returns fields with the errors in them rendered. The fields belong to an error, so
// they're copied rather than changed in place.
func (r *renderer) renderFields(fields []slog.Attr) []slog.Attr {
	if !slices.ContainsFunc(fields, attrHasError) {
		return fields
	}

	rendered := make([]slog.Attr, len(fields))
	for index, field := range fields {
		rendered[index] = mapErrors(field, r.renderField)
	}

	return rendered
}

// renderField renders an error found in a field, so its causes are kept out of the logs if it's
// opaque, as they would be anywhere else.
func (r *renderer) renderField(err error) slog.Value {
	if r.fieldNesting >= maxFieldNesting || *r.fieldErrorsLeft == 0 {
		return slog.GroupValue(slog.String("message", tooDeepMessage))
	}
	*r.fieldErrorsLeft--

	nested := renderer{fieldNesting: r.fieldNesting + 1, fieldErrorsLeft: r.fieldErrorsLeft}
	return nested.value(err)
}

// hiddenText is an error's Error text, and what's logged in its place.
type hiddenText struct {
	text        string
	replacement string
}

// text is the part of the whole error's message contributed by an error and its causes.
type text struct {
	message string
	// joined is true if message is the messages of several causes separated by "; ", with nothing
	// else, so it needs brackets if it becomes part of a longer message.
	joined bool
}

// bracketed returns t's message, in brackets if it's a join of several messages.
func (t text) bracketed() string {
	if t.joined {
		return "[" + t.message + "]"
	}

	return t.message
}

// render returns err's node in the tree, and its contribution to the whole error's message. Each
// error's promoted fields are collected before its causes', so outer errors win.
func (r *renderer) render(err error, depth int) (slog.Value, text) {
	if err == nil {
		return slog.AnyValue(nil), text{}
	}

	// A nil pointer's other methods may dereference it, so only Error is used, as fmt would.
	if isNilPointer(err) {
		message := safeError(err)
		return slog.GroupValue(slog.String("message", message)), text{message: message}
	}

	r.promote(err)

	// Errors that already know how to render themselves for slog are left to do so, unless they
	// implement one of errslog's own interfaces. Their causes are not rendered, and their Error
	// text isn't used either, as without errslog slog would only log their LogValue.
	if valuer, ok := err.(slog.LogValuer); ok && !isErrslogAware(err) {
		value, logged := resolveValuer(valuer)
		r.hide(err, logged.message)
		return value, logged
	}

	causes := unwrap(err)

	if isOpaque(err) {
		message, hasMessage := nodeMessage(err, causes, nil)
		r.hide(err, message)
		return slog.GroupValue(r.errorAttrs(err, message, hasMessage)...), text{message: message}
	}

	if depth >= maxDepth {
		return r.renderTruncated(err, causes)
	}

	hiddenFrom := len(r.hidden)
	causesAttr, causeTexts := r.renderCauses(err, causes, depth)

	message, hasMessage := nodeMessage(err, causes, r.hidden[hiddenFrom:])
	attrs := r.errorAttrs(err, message, hasMessage)
	if causesAttr.Key != "" {
		attrs = append(attrs, causesAttr)
	}

	return slog.GroupValue(attrs...), joinTexts(text{message: message}, causeTexts)
}

// renderCauses renders err's causes, returning the attribute they're logged under in err's node,
// and their contributions to the whole error's message.
func (r *renderer) renderCauses(err error, causes []error, depth int) (slog.Attr, []text) {
	if _, ok := err.(multiUnwrapper); !ok {
		if len(causes) != 1 || causes[0] == nil {
			return slog.Attr{}, nil
		}

		value, causeText := r.render(causes[0], depth+1)
		return slog.Attr{Key: "cause", Value: value}, []text{causeText}
	}

	attrs := make([]slog.Attr, 0, len(causes))
	texts := make([]text, 0, len(causes))
	for index, cause := range causes {
		if cause == nil {
			continue
		}

		value, causeText := r.render(cause, depth+1)
		attrs = append(attrs, slog.Attr{Key: strconv.Itoa(index), Value: value})
		texts = append(texts, causeText)
	}

	if len(attrs) == 0 {
		return slog.Attr{}, nil
	}

	return slog.Attr{Key: "causes", Value: slog.GroupValue(attrs...)}, texts
}

// renderTruncated returns the node of err, an error at the depth limit, without its causes. As
// its message includes its causes' text, they're still searched for text that must be hidden.
func (r *renderer) renderTruncated(err error, causes []error) (slog.Value, text) {
	hiddenFrom := len(r.hidden)
	checked := r.hideCauses(causes, maxDepth)
	hidden := r.hidden[hiddenFrom:]

	var logged text
	var hasMessage bool
	messager, isMessager := err.(MessageError)
	switch {
	case isMessager:
		// Unlike an error's Error text, its LogMessage doesn't include its causes' text.
		causesText := text{message: tooDeepMessage}
		if checked {
			causesText = joinTexts(text{}, errorTexts(causes, hidden))
		}
		logged = wrapText(text{message: messager.LogMessage()}, causesText)
		hasMessage = logged.message != ""
	case checked:
		logged.message, hasMessage = nodeMessage(err, nil, hidden)
	default:
		logged.message, hasMessage = tooDeepMessage, true
	}

	if !checked {
		// err's Error text is hidden as a whole instead, including the text found so far.
		r.hidden = r.hidden[:hiddenFrom]
		r.hide(err, logged.message)
	}

	attrs := append(r.errorAttrs(err, logged.message, hasMessage), slog.Bool("truncated", true))
	return slog.GroupValue(attrs...), logged
}

// hideCauses records the hidden text of the opaque and log valuer errors among causes, without
// rendering them, down to the given number of levels. It reports whether it reached the bottom.
func (r *renderer) hideCauses(causes []error, levels int) bool {
	for _, cause := range causes {
		if cause == nil || isNilPointer(cause) {
			continue
		}
		if levels == 0 {
			return false
		}

		if valuer, ok := cause.(slog.LogValuer); ok && !isErrslogAware(cause) {
			_, logged := resolveValuer(valuer)
			r.hide(cause, logged.message)
			continue
		}

		grandcauses := unwrap(cause)
		if isOpaque(cause) {
			message, _ := nodeMessage(cause, grandcauses, nil)
			r.hide(cause, message)
			continue
		}

		if !r.hideCauses(grandcauses, levels-1) {
			return false
		}
	}

	return true
}

// hide records that err's Error text is logged as replacement, so that it's replaced in the
// Error text of the errors that wrap err too.
func (r *renderer) hide(err error, replacement string) {
	if hidden := safeError(err); hidden != "" && hidden != replacement {
		r.hidden = append(r.hidden, hiddenText{text: hidden, replacement: replacement})
	}
}

// promote collects err's promoted fields, skipping keys that have already been collected.
func (r *renderer) promote(err error) {
	promoter, ok := err.(PromotedAttrsError)
	if !ok {
		return
	}

	for _, attr := range promoter.LogPromotedAttrs() {
		if attr.Equal(slog.Attr{}) {
			continue
		}
		if _, seen := r.seen[attr.Key]; seen {
			continue
		}
		if r.seen == nil {
			r.seen = make(map[string]struct{})
		}

		r.seen[attr.Key] = struct{}{}
		r.promoted = append(r.promoted, attr)
	}
}

// resolveValuer returns the value logged for an error that renders itself, and its contribution
// to the whole error's message.
func resolveValuer(valuer slog.LogValuer) (slog.Value, text) {
	value := slog.AnyValue(valuer).Resolve()
	if value.Kind() == slog.KindString {
		return value, text{message: value.String()}
	}

	return value, text{}
}

// wrapText returns the message of an error with the given message, wrapping a cause with the given
// message, e.g. "select meal: query meal". Either may be empty.
func wrapText(own, cause text) text {
	if cause.message == "" {
		return own
	}
	if own.message == "" {
		return cause
	}

	return text{message: own.message + ": " + cause.bracketed()}
}

// joinTexts returns the message of an error with the given message, wrapping causes with the given
// messages, e.g. "first; second". A single cause is used as is.
func joinTexts(own text, causes []text) text {
	parts := make([]string, 0, len(causes))
	var single text
	for _, cause := range causes {
		if cause.message == "" {
			continue
		}

		single = cause
		parts = append(parts, cause.bracketed())
	}

	switch len(parts) {
	case 0:
		return own
	case 1:
		return wrapText(own, single)
	default:
		return wrapText(own, text{message: strings.Join(parts, "; "), joined: true})
	}
}

// nodeMessage returns the message logged for err, and whether a message is logged at all. The
// text of causes rendered alongside it is cut out of its Error text, and hidden text replaced.
func nodeMessage(err error, causes []error, hidden []hiddenText) (string, bool) {
	if messager, ok := err.(MessageError); ok {
		message := messager.LogMessage()
		return message, message != ""
	}

	message, omit := trimCauses(safeError(err), err, causes)

	return replaceHidden(message, hidden), !omit
}

// errorTexts returns the Error text of each of errs, with hidden text replaced.
func errorTexts(errs []error, hidden []hiddenText) []text {
	texts := make([]text, 0, len(errs))
	for _, err := range errs {
		if err != nil {
			texts = append(texts, text{message: replaceHidden(safeError(err), hidden)})
		}
	}

	return texts
}

func replaceHidden(message string, hidden []hiddenText) string {
	for _, h := range hidden {
		message = strings.ReplaceAll(message, h.text, h.replacement)
	}

	return message
}

// errorAttrs returns the message and fields for err in its node of the tree, with room for its
// causes.
func (r *renderer) errorAttrs(err error, message string, hasMessage bool) []slog.Attr {
	attrs := make([]slog.Attr, 0, 3)

	if hasMessage {
		attrs = append(attrs, slog.String("message", message))
	}

	if attrser, ok := err.(AttrsError); ok {
		if fields := attrser.LogAttrs(); len(fields) > 0 {
			attrs = append(attrs, slog.Attr{
				Key:   "fields",
				Value: slog.GroupValue(r.renderFields(fields)...),
			})
		}
	}

	return attrs
}

// trimCauses removes the text of causes from message, following the conventions used by
// fmt.Errorf ("message: cause") and errors.Join (causes separated by newlines). It reports whether
// nothing is left of the message, in which case it should be omitted.
func trimCauses(message string, err error, causes []error) (string, bool) {
	switch err.(type) {
	case multiUnwrapper:
		texts := make([]string, 0, len(causes))
		for _, cause := range causes {
			if cause != nil {
				texts = append(texts, safeError(cause))
			}
		}
		if len(texts) > 0 && message == strings.Join(texts, "\n") {
			return "", true
		}

	case singleUnwrapper:
		if len(causes) != 1 || causes[0] == nil {
			break
		}

		causeText := safeError(causes[0])
		if message == causeText {
			return "", true
		}
		if trimmed, ok := strings.CutSuffix(message, ": "+causeText); ok {
			return trimmed, false
		}
	}

	return message, false
}

func unwrap(err error) []error {
	switch wrapped := err.(type) {
	case multiUnwrapper:
		return wrapped.Unwrap()
	case singleUnwrapper:
		return []error{wrapped.Unwrap()}
	default:
		return nil
	}
}

// safeError returns err's Error text, recovering from a panic in Error like fmt does, e.g. for a
// nil pointer returned as an error, so one broken error doesn't stop the rest from being logged.
func safeError(err error) (message string) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		if isNilPointer(err) {
			message = "<nil>"
			return
		}
		message = fmt.Sprintf("!PANIC: %v", recovered)
	}()

	return err.Error()
}

func isNilPointer(err error) bool {
	value := reflect.ValueOf(err)
	return value.Kind() == reflect.Pointer && value.IsNil()
}

func isErrslogAware(err error) bool {
	switch err.(type) {
	case MessageError, AttrsError:
		return true
	default:
		return false
	}
}

func isOpaque(err error) bool {
	opaque, ok := err.(OpaqueError)
	return ok && opaque.LogOpaque()
}
