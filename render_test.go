package errslog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/seeruk/go-errslog"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRender(t *testing.T) {
	t.Parallel()

	t.Run("nested Wrap errors render as a cause chain", func(t *testing.T) {
		err := errors.New("request timed out")
		err = errslog.Wrap(err, "query meal",
			slog.String("meal_id", "meal-123"),
		)
		err = errslog.Wrap(err, "load selection",
			slog.String("selection_id", "selection-456"),
		)

		test.EqOp(t, `level=ERROR msg="request failed" `+
			`error.message="load selection: query meal: request timed out" `+
			`error.tree.message="load selection" `+
			`error.tree.fields.selection_id=selection-456 `+
			`error.tree.cause.message="query meal" `+
			`error.tree.cause.fields.meal_id=meal-123 `+
			`error.tree.cause.cause.message="request timed out"`, logError(err))
	})

	t.Run("fmt.Errorf around a Wrap error keeps the inner error's fields", func(t *testing.T) {
		cause := errslog.With(errors.New("request timed out"),
			slog.String("meal_id", "meal-123"),
		)

		err := fmt.Errorf("repository failed: %w", cause)

		test.EqOp(t, `level=ERROR msg="request failed" `+
			`error.message="repository failed: request timed out" `+
			`error.tree.message="repository failed" `+
			`error.tree.cause.fields.meal_id=meal-123 `+
			`error.tree.cause.cause.message="request timed out"`, logError(err))
	})

	t.Run("empty message without causes is logged", func(t *testing.T) {
		test.EqOp(t, `level=ERROR msg="request failed" error.message="" error.tree.message=""`,
			logError(errors.New("")))
	})

	t.Run("multi-error keeps the position of causes after nil ones", func(t *testing.T) {
		err := multiError{
			message: "2 errors",
			causes:  []error{nil, errors.New("second"), nil, errors.New("fourth")},
		}

		test.EqOp(t, `level=ERROR msg="request failed" error.message="2 errors: [second; fourth]" `+
			`error.tree.message="2 errors" `+
			`error.tree.causes.1.message=second error.tree.causes.3.message=fourth`, logError(err))
	})

	t.Run("chain deeper than the limit is truncated", func(t *testing.T) {
		const layers = 70

		err := errors.New("root cause")
		for layer := range layers {
			err = fmt.Errorf("layer %d: %w", layer, err)
		}

		logged := logJSON(t, err)
		node := truncatedNode(t, logged)

		test.Eq[any](t, "layer 5: layer 4: layer 3: layer 2: layer 1: layer 0: root cause",
			node["message"])
		test.Eq[any](t, err.Error(), logged["message"])
	})

	t.Run("Wrap chain deeper than the limit keeps its root cause in the message", func(t *testing.T) {
		const layers = 70

		err := errors.New("root cause")
		for layer := range layers {
			err = errslog.Wrap(err, fmt.Sprintf("layer %d", layer))
		}

		logged := logJSON(t, err)
		node := truncatedNode(t, logged)

		test.Eq[any](t, "layer 5: layer 4: layer 3: layer 2: layer 1: layer 0: root cause",
			node["message"])
		test.Eq[any](t, err.Error(), logged["message"])
	})
}

// truncatedNode returns the node of the error at the depth limit in the tree of a logged error.
func truncatedNode(t *testing.T, logged map[string]any) map[string]any {
	t.Helper()

	const maxDepth = 64

	node, ok := logged["tree"].(map[string]any)
	must.True(t, ok)
	for range maxDepth {
		node, ok = node["cause"].(map[string]any)
		must.True(t, ok)
	}

	test.Eq[any](t, true, node["truncated"])
	test.MapNotContainsKey(t, node, "cause")

	return node
}

func TestRenderPanickingError(t *testing.T) {
	t.Parallel()

	t.Run("nil pointer error is logged as <nil>", func(t *testing.T) {
		var err *nilPointerError

		test.EqOp(t, `level=ERROR msg="request failed" error.message=<nil> error.tree.message=<nil>`,
			logError(err))
	})

	t.Run("nil pointer cause is logged as <nil>", func(t *testing.T) {
		var cause *nilPointerError
		err := fmt.Errorf("load meal: %w", cause)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load meal: <nil>" `+
			`error.tree.message="load meal" error.tree.cause.message=<nil>`, logError(err))
	})

	t.Run("nil pointer cause of Wrap is logged as <nil>", func(t *testing.T) {
		var cause *nilPointerError
		err := errslog.Wrap(cause, "load meal")

		test.EqError(t, err, "load meal: <nil>")
		test.EqOp(t, `level=ERROR msg="request failed" error.message="load meal: <nil>" `+
			`error.tree.message="load meal" error.tree.cause.message=<nil>`, logError(err))
	})

	t.Run("nil pointer whose Unwrap dereferences it is logged without unwrapping", func(t *testing.T) {
		var err *nilUnwrapError

		test.EqOp(t, `level=ERROR msg="request failed" error.message=<nil> error.tree.message=<nil>`,
			logError(err))
	})

	t.Run("nil pointer cause whose LogAttrs dereferences it is logged by its Error text", func(t *testing.T) {
		var cause *nilAttrsError
		err := fmt.Errorf("load meal: %w", cause)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load meal: attrs error" `+
			`error.tree.message="load meal" error.tree.cause.message="attrs error"`, logError(err))
	})

	t.Run("other panics are logged in the message", func(t *testing.T) {
		test.EqOp(t, `level=ERROR msg="request failed" error.message="!PANIC: boom" `+
			`error.tree.message="!PANIC: boom"`, logError(panickingError{}))
	})
}

func TestRenderDeduplication(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "fmt.Errorf chain logs each layer's own text",
			err:  fmt.Errorf("select meal: %w", fmt.Errorf("query meal: %w", context.DeadlineExceeded)),
			want: `error.message="select meal: query meal: context deadline exceeded" ` +
				`error.tree.message="select meal" error.tree.cause.message="query meal" ` +
				`error.tree.cause.cause.message="context deadline exceeded"`,
		},
		{
			name: "message not ending with the cause's text is kept whole",
			err:  wrapperError{message: "something else entirely", cause: errors.New("timeout")},
			want: `error.message="something else entirely: timeout" ` +
				`error.tree.message="something else entirely" error.tree.cause.message=timeout`,
		},
		{
			name: "message equal to the cause's text is left out",
			err:  wrapperError{message: "timeout", cause: errors.New("timeout")},
			want: `error.message=timeout error.tree.cause.message=timeout`,
		},
		{
			name: "errors.Join logs only its causes",
			err:  errors.Join(errors.New("first"), errors.New("second")),
			want: `error.message="first; second" ` +
				`error.tree.causes.0.message=first error.tree.causes.1.message=second`,
		},
		{
			name: "multi-error message other than its causes' text is kept",
			err:  multiError{message: "2 errors", causes: []error{errors.New("first"), errors.New("second")}},
			want: `error.message="2 errors: [first; second]" error.tree.message="2 errors" ` +
				`error.tree.causes.0.message=first error.tree.causes.1.message=second`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, `level=ERROR msg="request failed" `+tt.want, logError(tt.err))
		})
	}
}

func TestOpaqueError(t *testing.T) {
	t.Parallel()

	t.Run("cause text and causes are not logged", func(t *testing.T) {
		cause := errors.New("bad token hunter2")
		err := opaqueError{opaque: true, cause: cause}

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="cannot resolve secret" `+
			`error.tree.message="cannot resolve secret"`, output)
		test.StrNotContains(t, output, "hunter2")
	})

	t.Run("wrapped opaque error doesn't log its cause", func(t *testing.T) {
		cause := errors.New("bad token hunter2")
		err := errslog.Wrap(opaqueError{opaque: true, cause: cause}, "load config")

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load config: cannot resolve secret" `+
			`error.tree.message="load config" error.tree.cause.message="cannot resolve secret"`, output)
		test.StrNotContains(t, output, "hunter2")
		test.ErrorIs(t, err, cause)
	})

	t.Run("opaque error at the depth limit doesn't log its cause", func(t *testing.T) {
		const maxDepth = 64

		var err error = opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
		for range maxDepth {
			err = errslog.Wrap(err, "layer")
		}

		output := mustMarshal(t, logJSON(t, err))

		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, output, "truncated")
	})

	t.Run("cause isn't logged through a wrapper with several %w verbs", func(t *testing.T) {
		secret := opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
		err := fmt.Errorf("%w: %w", errors.New("config"), secret)

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" `+
			`error.message="config: cannot resolve secret: [config; cannot resolve secret]" `+
			`error.tree.message="config: cannot resolve secret" `+
			`error.tree.causes.0.message=config error.tree.causes.1.message="cannot resolve secret"`, output)
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("cause isn't logged through a wrapper with %w in the middle", func(t *testing.T) {
		secret := opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
		err := fmt.Errorf("retry %w later", secret)

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" `+
			`error.message="retry cannot resolve secret later: cannot resolve secret" `+
			`error.tree.message="retry cannot resolve secret later" `+
			`error.tree.cause.message="cannot resolve secret"`, output)
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("cause isn't logged by a truncated error above the opaque error", func(t *testing.T) {
		const layers = 100

		var err error = opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
		for layer := range layers {
			err = fmt.Errorf("layer %d: %w", layer, err)
		}

		logged := logJSON(t, err)
		output := mustMarshal(t, logged)

		test.StrContains(t, output, `"truncated":true`)
		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, logError(err), "hunter2")
		test.Eq[any](t, strings.TrimSuffix(err.Error(), ": bad token hunter2"), logged["message"])
	})

	t.Run("truncated error too deep to check is redacted in its wrappers too", func(t *testing.T) {
		const layers = 140

		var err error = opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
		for layer := range layers {
			err = fmt.Errorf("layer %d: %w", layer, err)
		}
		err = fmt.Errorf("retry %w later", err)

		logged := logJSON(t, err)
		output := mustMarshal(t, logged)

		message, ok := logged["message"].(string)
		must.True(t, ok)
		test.StrContains(t, message, "layer 77: <redacted: too deep> later")
		test.StrNotContains(t, output, "cannot resolve secret")
		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, logError(err), "hunter2")
	})

	t.Run("cause isn't logged by a truncated Wrap error above the opaque error", func(t *testing.T) {
		const layers = 100

		var err error = opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
		for layer := range layers {
			err = errslog.Wrap(err, fmt.Sprintf("layer %d", layer))
		}

		logged := logJSON(t, err)
		node := truncatedNode(t, logged)

		nodeMessage, ok := node["message"].(string)
		must.True(t, ok)
		test.StrHasPrefix(t, "layer 35: layer 34: ", nodeMessage)
		test.StrHasSuffix(t, "layer 0: cannot resolve secret", nodeMessage)
		test.Eq[any](t, strings.TrimSuffix(err.Error(), ": bad token hunter2"), logged["message"])
		test.StrNotContains(t, mustMarshal(t, logged), "hunter2")
		test.StrNotContains(t, logError(err), "hunter2")
	})

	t.Run("truncated Wrap error too deep to check logs its own message only", func(t *testing.T) {
		const layers = 140

		var err error = opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
		for layer := range layers {
			err = errslog.Wrap(err, fmt.Sprintf("layer %d", layer))
		}
		err = fmt.Errorf("retry %w later", err)

		logged := logJSON(t, err)
		output := mustMarshal(t, logged)

		test.Eq[any](t, "layer 76: <redacted: too deep>", truncatedNode(t, logged)["message"])
		message, ok := logged["message"].(string)
		must.True(t, ok)
		test.StrHasPrefix(t, "retry layer 139: layer 138: ", message)
		test.StrContains(t, message, "layer 76: <redacted: too deep> later: layer 139: ")
		test.StrHasSuffix(t, "layer 77: layer 76: <redacted: too deep>", message)
		test.StrNotContains(t, output, "cannot resolve secret")
		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, logError(err), "hunter2")
	})

	t.Run("opaque multi-error doesn't log its causes", func(t *testing.T) {
		err := opaqueJoinError{causes: []error{errors.New("bad token hunter2"), errors.New("expired")}}

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message=""`, output)
		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("opaque multi-error's causes aren't logged through a wrapper with %w in the middle", func(t *testing.T) {
		secret := opaqueJoinError{causes: []error{errors.New("bad token hunter2"), errors.New("expired")}}
		err := fmt.Errorf("retry %w later", secret)

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="retry  later" `+
			`error.tree.message="retry  later"`, output)
		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("opaque MessageError's text is replaced with its LogMessage in its wrappers", func(t *testing.T) {
		secret := opaqueMessageError{cause: errors.New("bad token hunter2")}
		err := fmt.Errorf("retry %w later", secret)

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" `+
			`error.message="retry secret unavailable later: secret unavailable" `+
			`error.tree.message="retry secret unavailable later" `+
			`error.tree.cause.message="secret unavailable"`, output)
		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("opaque AttrsError logs its own fields but not its causes", func(t *testing.T) {
		cause := errslog.Wrap(errors.New("bad token hunter2"), "fetch token", "token", "hunter2")
		err := opaqueAttrsError{cause: cause}

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="cannot resolve secret" `+
			`error.tree.message="cannot resolve secret" error.tree.fields.secret_name=api-key`, output)
		test.StrNotContains(t, output, "hunter2")
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("causes are logged when LogOpaque returns false", func(t *testing.T) {
		err := opaqueError{opaque: false, cause: errors.New("bad token")}

		test.EqOp(t, `level=ERROR msg="request failed" error.message="cannot resolve secret: bad token" `+
			`error.tree.message="cannot resolve secret" error.tree.cause.message="bad token"`, logError(err))
	})
}

func TestErrorsInFields(t *testing.T) {
	t.Parallel()

	secret := func() error {
		return opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
	}
	renderedSecret := map[string]any{
		"message": "cannot resolve secret",
		"tree":    map[string]any{"message": "cannot resolve secret"},
	}

	t.Run("opaque error in a field doesn't log its cause", func(t *testing.T) {
		err := errslog.Wrap(errors.New("timeout"), "load config", "secret_error", secret())

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load config: timeout" `+
			`error.tree.message="load config" `+
			`error.tree.fields.secret_error.message="cannot resolve secret" `+
			`error.tree.fields.secret_error.tree.message="cannot resolve secret" `+
			`error.tree.cause.message=timeout`, logError(err))
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("opaque error in a promoted field doesn't log its cause", func(t *testing.T) {
		err := errslog.Wrap(errors.New("timeout"), "load config",
			errslog.Promote("secret_error", secret()))

		logged := logJSON(t, err)

		test.Eq[any](t, map[string]any{"secret_error": renderedSecret}, logged["fields"])
		test.StrNotContains(t, mustMarshal(t, logged), "hunter2")
		test.StrNotContains(t, logError(err), "hunter2")
	})

	t.Run("opaque error in a group in a field doesn't log its cause", func(t *testing.T) {
		err := errslog.With(errors.New("timeout"), slog.Group("upstream", "error", secret()))

		logged := logJSON(t, err)

		tree, ok := logged["tree"].(map[string]any)
		must.True(t, ok)
		test.Eq[any](t, map[string]any{"upstream": map[string]any{"error": renderedSecret}},
			tree["fields"])
		test.StrNotContains(t, mustMarshal(t, logged), "hunter2")
		test.StrNotContains(t, logError(err), "hunter2")
	})

	t.Run("opaque error in a field logged through the handler doesn't log its cause", func(t *testing.T) {
		var output bytes.Buffer
		logger := newHandlerLogger(&output)

		logger.Error("failed", "error", errslog.With(errors.New("timeout"), "secret_error", secret()))

		test.StrContains(t, output.String(),
			`error.tree.fields.secret_error.message="cannot resolve secret"`)
		test.StrNotContains(t, output.String(), "hunter2")
	})

	t.Run("error containing itself in a field is rendered 8 levels deep", func(t *testing.T) {
		const maxFieldNesting = 8

		logged := logJSONWithin(t, 10*time.Second, selfReferencingError{copies: 1})

		node := logged
		for range maxFieldNesting {
			tree, ok := node["tree"].(map[string]any)
			must.True(t, ok)
			fields, ok := tree["fields"].(map[string]any)
			must.True(t, ok)
			node, ok = fields["self0"].(map[string]any)
			must.True(t, ok)
		}

		test.Eq[any](t, map[string]any{"message": "<redacted: too deep>"},
			node["tree"].(map[string]any)["fields"].(map[string]any)["self0"])
	})

	t.Run("at most 256 errors in fields are rendered for each logged error", func(t *testing.T) {
		const maxFieldErrors = 256

		logged := logJSONWithin(t, 10*time.Second, selfReferencingError{copies: 4})

		test.EqOp(t, 1+maxFieldErrors, countRenderedErrors(logged))
	})
}

// logJSONWithin logs err with a JSON handler, failing the test if that takes longer than timeout,
// and returns the decoded "error" attribute.
func logJSONWithin(t *testing.T, timeout time.Duration, err error) map[string]any {
	t.Helper()

	done := make(chan []byte, 1)
	go func() {
		var output bytes.Buffer
		slog.New(slog.NewJSONHandler(&output, nil)).Error("failed", errslog.Attr(err))
		done <- output.Bytes()
	}()

	var output []byte
	select {
	case output = <-done:
	case <-time.After(timeout):
		t.Fatalf("logging the error took longer than %s", timeout)
	}

	var record map[string]any
	must.NoError(t, json.Unmarshal(output, &record))

	logged, ok := record["error"].(map[string]any)
	must.True(t, ok)

	return logged
}

// countRenderedErrors returns how many errors were rendered in a decoded log value.
func countRenderedErrors(value any) int {
	group, ok := value.(map[string]any)
	if !ok {
		return 0
	}

	var count int
	if _, ok := group["tree"]; ok {
		count++
	}
	for _, child := range group {
		count += countRenderedErrors(child)
	}

	return count
}

func TestLogValuerError(t *testing.T) {
	t.Parallel()

	t.Run("LogValue is logged instead of the Error text and causes", func(t *testing.T) {
		err := errslog.Wrap(valuerError{cause: errors.New("hidden")}, "load meal")

		// The valuer's Error text isn't used in the message either, as it may contain what its
		// LogValue leaves out.
		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load meal" `+
			`error.tree.message="load meal" error.tree.cause.code=42`, output)
		test.StrNotContains(t, output, "hidden")
	})

	t.Run("Error text isn't logged through a wrapper with %w in the middle", func(t *testing.T) {
		err := fmt.Errorf("retry %w later", valuerError{cause: errors.New("hidden")})

		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="retry  later" `+
			`error.tree.message="retry  later" error.tree.cause.code=42`, output)
		test.StrNotContains(t, output, "hidden")
	})

	t.Run("Error text isn't logged by a truncated error above it", func(t *testing.T) {
		const layers = 100

		var err error = valuerError{cause: errors.New("hidden")}
		for layer := range layers {
			err = fmt.Errorf("layer %d: %w", layer, err)
		}

		output := mustMarshal(t, logJSON(t, err))

		test.StrContains(t, output, `"truncated":true`)
		test.StrNotContains(t, output, "hidden")
	})

	t.Run("string LogValue is used in the message", func(t *testing.T) {
		err := errslog.Wrap(stringValuerError{}, "load meal")
		output := logError(err)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load meal: redacted" `+
			`error.tree.message="load meal" error.tree.cause=redacted`, output)
		test.StrNotContains(t, output, "hunter2")
	})

	t.Run("MessageError takes precedence over LogValue", func(t *testing.T) {
		err := messageValuerError{}

		test.EqOp(t, `level=ERROR msg="request failed" error.message=logged error.tree.message=logged`,
			logError(err))
	})

	t.Run("AttrsError takes precedence over LogValue", func(t *testing.T) {
		err := attrsValuerError{}

		test.EqOp(t, `level=ERROR msg="request failed" error.message=error `+
			`error.tree.message=error error.tree.fields.id=1`, logError(err))
	})
}

func TestOptionalInterfaces(t *testing.T) {
	t.Parallel()

	t.Run("AttrsError alone keeps the Error text without its cause's text", func(t *testing.T) {
		err := attrsOnlyError{cause: errors.New("timeout")}

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load meal: timeout" `+
			`error.tree.message="load meal" error.tree.fields.meal_id=meal-1 `+
			`error.tree.cause.message=timeout`, logError(err))
	})

	t.Run("MessageError alone replaces the Error text", func(t *testing.T) {
		err := messageOnlyError{message: "meal not found"}

		test.EqOp(t, `level=ERROR msg="request failed" error.message="meal not found" `+
			`error.tree.message="meal not found"`, logError(err))
	})

	t.Run("empty LogMessage leaves out the message", func(t *testing.T) {
		err := messageOnlyError{message: "", cause: errors.New("timeout")}

		test.EqOp(t, `level=ERROR msg="request failed" error.message=timeout `+
			`error.tree.cause.message=timeout`, logError(err))
	})
}

type wrapperError struct {
	message string
	cause   error
}

func (e wrapperError) Error() string {
	return e.message
}

func (e wrapperError) Unwrap() error {
	return e.cause
}

type multiError struct {
	message string
	causes  []error
}

func (e multiError) Error() string {
	return e.message
}

func (e multiError) Unwrap() []error {
	return e.causes
}

type opaqueError struct {
	opaque bool
	cause  error
}

func (e opaqueError) Error() string {
	return "cannot resolve secret: " + e.cause.Error()
}

func (e opaqueError) Unwrap() error {
	return e.cause
}

func (e opaqueError) LogOpaque() bool {
	return e.opaque
}

// opaqueJoinError's Error text is its causes' text separated by newlines, as with errors.Join.
type opaqueJoinError struct {
	causes []error
}

func (e opaqueJoinError) Error() string {
	return errors.Join(e.causes...).Error()
}

func (e opaqueJoinError) Unwrap() []error {
	return e.causes
}

func (opaqueJoinError) LogOpaque() bool {
	return true
}

type opaqueMessageError struct {
	cause error
}

func (e opaqueMessageError) Error() string {
	return "cannot resolve secret: " + e.cause.Error()
}

func (e opaqueMessageError) Unwrap() error {
	return e.cause
}

func (opaqueMessageError) LogMessage() string {
	return "secret unavailable"
}

func (opaqueMessageError) LogOpaque() bool {
	return true
}

type opaqueAttrsError struct {
	cause error
}

func (e opaqueAttrsError) Error() string {
	return "cannot resolve secret: " + e.cause.Error()
}

func (e opaqueAttrsError) Unwrap() error {
	return e.cause
}

func (opaqueAttrsError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.String("secret_name", "api-key")}
}

func (opaqueAttrsError) LogOpaque() bool {
	return true
}

type valuerError struct {
	cause error
}

func (e valuerError) Error() string {
	return "valuer: " + e.cause.Error()
}

func (e valuerError) Unwrap() error {
	return e.cause
}

func (e valuerError) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("code", 42))
}

type stringValuerError struct{}

func (stringValuerError) Error() string {
	return "secret: hunter2"
}

func (stringValuerError) LogValue() slog.Value {
	return slog.StringValue("redacted")
}

type messageValuerError struct{}

func (messageValuerError) Error() string {
	return "error"
}

func (messageValuerError) LogMessage() string {
	return "logged"
}

func (messageValuerError) LogValue() slog.Value {
	return slog.StringValue("valuer")
}

type attrsValuerError struct{}

func (attrsValuerError) Error() string {
	return "error"
}

func (attrsValuerError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.Int("id", 1)}
}

func (attrsValuerError) LogValue() slog.Value {
	return slog.StringValue("valuer")
}

type attrsOnlyError struct {
	cause error
}

func (e attrsOnlyError) Error() string {
	return "load meal: " + e.cause.Error()
}

func (e attrsOnlyError) Unwrap() error {
	return e.cause
}

func (e attrsOnlyError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.String("meal_id", "meal-1")}
}

type messageOnlyError struct {
	message string
	cause   error
}

func (e messageOnlyError) Error() string {
	if e.cause == nil {
		return "error text"
	}
	return "error text: " + e.cause.Error()
}

func (e messageOnlyError) Unwrap() error {
	return e.cause
}

func (e messageOnlyError) LogMessage() string {
	return e.message
}

type nilPointerError struct {
	message string
}

func (e *nilPointerError) Error() string {
	return e.message
}

type nilUnwrapError struct {
	message string
	cause   error
}

func (e *nilUnwrapError) Error() string {
	return e.message
}

func (e *nilUnwrapError) Unwrap() error {
	return e.cause
}

type nilAttrsError struct {
	id int
}

func (*nilAttrsError) Error() string {
	return "attrs error"
}

func (e *nilAttrsError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.Int("id", e.id)}
}

// selfReferencingError has the given number of fields that each contain the error itself.
type selfReferencingError struct {
	copies int
}

func (selfReferencingError) Error() string {
	return "self-referencing"
}

func (e selfReferencingError) LogAttrs() []slog.Attr {
	attrs := make([]slog.Attr, e.copies)
	for index := range attrs {
		attrs[index] = slog.Any("self"+strconv.Itoa(index), e)
	}

	return attrs
}

type panickingError struct{}

func (panickingError) Error() string {
	panic("boom")
}
