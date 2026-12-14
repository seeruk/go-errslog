package errslog_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"testing/slogtest"
	"time"

	"github.com/seeruk/go-errslog"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestHandler(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		configure func(*slog.Logger) *slog.Logger
		attrs     []any
		want      string
	}{
		{
			name:      "error in the record's attributes is rendered",
			configure: func(logger *slog.Logger) *slog.Logger { return logger },
			attrs:     []any{"error", testError()},
			want: "level=ERROR msg=failed " +
				`error.message="query: timeout" error.fields.request_id=req-1 ` +
				"error.tree.message=query error.tree.fields.meal_id=meal-123 " +
				"error.tree.fields.request_id=req-1 error.tree.cause.message=timeout",
		},
		{
			name: "error added with Logger.With is rendered",
			configure: func(logger *slog.Logger) *slog.Logger {
				return logger.With("error", testError())
			},
			want: "level=ERROR msg=failed " +
				`error.message="query: timeout" error.fields.request_id=req-1 ` +
				"error.tree.message=query error.tree.fields.meal_id=meal-123 " +
				"error.tree.fields.request_id=req-1 error.tree.cause.message=timeout",
		},
		{
			name: "error logged after Logger.WithGroup is rendered in the group",
			configure: func(logger *slog.Logger) *slog.Logger {
				return logger.WithGroup("operation")
			},
			attrs: []any{"error", testError()},
			want: "level=ERROR msg=failed " +
				`operation.error.message="query: timeout" ` +
				"operation.error.fields.request_id=req-1 " +
				"operation.error.tree.message=query " +
				"operation.error.tree.fields.meal_id=meal-123 " +
				"operation.error.tree.fields.request_id=req-1 " +
				"operation.error.tree.cause.message=timeout",
		},
		{
			name:      "error inside a group attribute is rendered",
			configure: func(logger *slog.Logger) *slog.Logger { return logger },
			attrs:     []any{slog.Group("operation", "error", testError())},
			want: "level=ERROR msg=failed " +
				`operation.error.message="query: timeout" ` +
				"operation.error.fields.request_id=req-1 " +
				"operation.error.tree.message=query " +
				"operation.error.tree.fields.meal_id=meal-123 " +
				"operation.error.tree.fields.request_id=req-1 " +
				"operation.error.tree.cause.message=timeout",
		},
		{
			name:      "group keeps its other attributes around an error",
			configure: func(logger *slog.Logger) *slog.Logger { return logger },
			attrs:     []any{slog.Group("operation", "status", 504, "error", errors.New("timeout"))},
			want: "level=ERROR msg=failed operation.status=504 " +
				"operation.error.message=timeout operation.error.tree.message=timeout",
		},
		{
			name:      "error under any key is rendered",
			configure: func(logger *slog.Logger) *slog.Logger { return logger },
			attrs:     []any{"random_attr_name", testError()},
			want: "level=ERROR msg=failed " +
				`random_attr_name.message="query: timeout" random_attr_name.fields.request_id=req-1 ` +
				"random_attr_name.tree.message=query random_attr_name.tree.fields.meal_id=meal-123 " +
				"random_attr_name.tree.fields.request_id=req-1 random_attr_name.tree.cause.message=timeout",
		},
		{
			name:      "record keeps its other attributes and their order around an error",
			configure: func(logger *slog.Logger) *slog.Logger { return logger },
			attrs:     []any{"a", 1, "error", errors.New("timeout"), "b", "two"},
			want: "level=ERROR msg=failed a=1 " +
				"error.message=timeout error.tree.message=timeout b=two",
		},
		{
			name:      "non-error attribute is logged as is",
			configure: func(logger *slog.Logger) *slog.Logger { return logger },
			attrs:     []any{"status", 504},
			want:      "level=ERROR msg=failed status=504",
		},
		{
			name:      "nil pointer error is logged as <nil>",
			configure: func(logger *slog.Logger) *slog.Logger { return logger },
			attrs:     []any{"error", (*nilPointerError)(nil)},
			want:      "level=ERROR msg=failed error.message=<nil> error.tree.message=<nil>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := tt.configure(newHandlerLogger(&output))

			logger.Error("failed", tt.attrs...)

			test.EqOp(t, tt.want, strings.TrimSpace(output.String()))
		})
	}
}

func TestHandlerWithEmptyGroupAddsNoGroup(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer
	handler := errslog.NewHandler(slog.NewTextHandler(&output, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	}))

	// Logger.WithGroup ignores an empty name itself, so the handler is called directly.
	logger := slog.New(handler.WithGroup(""))
	logger.Error("failed", "error", errors.New("timeout"))

	test.EqOp(t, "level=ERROR msg=failed error.message=timeout error.tree.message=timeout",
		strings.TrimSpace(output.String()))
}

func TestHandlerWithAttrsLeavesTheCallersAttrsUnchanged(t *testing.T) {
	t.Parallel()

	err := errors.New("timeout")
	attrs := []slog.Attr{slog.String("request_id", "req-1"), slog.Any("error", err)}

	errslog.NewHandler(slog.DiscardHandler).WithAttrs(attrs)

	test.EqOp(t, "req-1", attrs[0].Value.String())
	logged, ok := attrs[1].Value.Any().(error)
	must.True(t, ok)
	test.EqOp(t, err, logged)
}

func TestHandlerWithAttrsDoesNotRenderErrorsForMultiHandlerSiblings(t *testing.T) {
	t.Parallel()

	var wrappedOutput, siblingOutput bytes.Buffer
	options := &slog.HandlerOptions{ReplaceAttr: removeTime}
	logger := slog.New(slog.NewMultiHandler(
		errslog.NewHandler(slog.NewTextHandler(&wrappedOutput, options)),
		slog.NewTextHandler(&siblingOutput, options),
	))

	logger.With("error", errors.New("timeout")).Error("failed")

	test.EqOp(t, "level=ERROR msg=failed error.message=timeout error.tree.message=timeout",
		strings.TrimSpace(wrappedOutput.String()))
	test.EqOp(t, "level=ERROR msg=failed error=timeout", strings.TrimSpace(siblingOutput.String()))
}

func TestJSONHandlerRendersNestedTree(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer
	logger := slog.New(errslog.NewHandler(slog.NewJSONHandler(&output, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	})))

	logger.Error("something went wrong", "random_attr_name", searchError())

	var record map[string]any
	must.NoError(t, json.Unmarshal(output.Bytes(), &record))

	want := map[string]any{
		"level": "ERROR",
		"msg":   "something went wrong",
		"random_attr_name": map[string]any{
			"message": "searching: [jet2: [flights: unexpected status; hotels: context deadline exceeded]; " +
				"tui: context deadline exceeded]",
			"fields": map[string]any{"search_id": "abc", "status_code": float64(503)},
			"tree": map[string]any{
				"message": "searching",
				"fields":  map[string]any{"search_id": "abc"},
				"cause": map[string]any{
					"causes": map[string]any{
						"0": map[string]any{
							"message": "jet2",
							"cause": map[string]any{
								"causes": map[string]any{
									"0": map[string]any{
										"message": "flights",
										"fields":  map[string]any{"status_code": float64(503)},
										"cause":   map[string]any{"message": "unexpected status"},
									},
									"1": map[string]any{
										"message": "hotels",
										"cause":   map[string]any{"message": "context deadline exceeded"},
									},
								},
							},
						},
						"1": map[string]any{
							"message": "tui",
							"cause":   map[string]any{"message": "context deadline exceeded"},
						},
					},
				},
			},
		},
	}

	test.Eq(t, want, record)
}

func TestHandlerConformsToSlogtest(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer
	newHandler := func(*testing.T) slog.Handler {
		output.Reset()
		return errslog.NewHandler(slog.NewJSONHandler(&output, nil))
	}
	result := func(t *testing.T) map[string]any {
		t.Helper()

		var record map[string]any
		must.NoError(t, json.Unmarshal(output.Bytes(), &record))

		return record
	}

	slogtest.Run(t, newHandler, result)
}

func TestNewHandlerPanicsOnNil(t *testing.T) {
	t.Parallel()

	test.Panic(t, func() {
		errslog.NewHandler(nil)
	})
}

// Not parallel, as AllocsPerRun counts allocations made by every goroutine.
func TestHandlerWithoutErrorsAddsNoAllocations(t *testing.T) {
	ctx := t.Context()
	record := recordWithoutErrors()
	bare := slog.DiscardHandler
	wrapped := errslog.NewHandler(slog.DiscardHandler)

	bareAllocs := testing.AllocsPerRun(100, func() {
		_ = bare.Handle(ctx, record)
	})
	wrappedAllocs := testing.AllocsPerRun(100, func() {
		_ = wrapped.Handle(ctx, record)
	})

	test.EqOp(t, bareAllocs, wrappedAllocs)
}

// Not parallel, as AllocsPerRun counts allocations made by every goroutine.
func TestHandlerWithAttrsWithoutErrorsOnlyAllocatesTheHandler(t *testing.T) {
	attrs := []slog.Attr{slog.String("request_id", "req-1"), slog.Int("attempt", 2)}
	handler := errslog.NewHandler(slog.DiscardHandler)

	allocs := testing.AllocsPerRun(100, func() {
		_ = handler.WithAttrs(attrs)
	})

	test.EqOp(t, 1.0, allocs)
}

func BenchmarkHandlerHandleWithoutErrors(b *testing.B) {
	ctx := b.Context()
	record := recordWithoutErrors()
	handler := errslog.NewHandler(slog.DiscardHandler)

	b.ReportAllocs()
	for b.Loop() {
		_ = handler.Handle(ctx, record)
	}
}

func recordWithoutErrors() slog.Record {
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "served", 0)
	record.AddAttrs(
		slog.String("method", "GET"),
		slog.String("path", "/meals/meal-123"),
		slog.Int("status", 200),
		slog.Int64("bytes", 123456),
		slog.Duration("elapsed", 1500*time.Millisecond),
		slog.Group("request", slog.String("id", "req-1"), slog.Float64("sample_rate", 0.25)),
	)

	return record
}

func ExampleNewHandler() {
	err := errslog.Wrap(errors.New("timeout"), "query", "meal_id", "123")
	handler := errslog.NewHandler(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	}))
	logger := slog.New(handler)

	logger.Error("failed", "error", err)

	// Output:
	// level=ERROR msg=failed error.message="query: timeout" error.tree.message=query error.tree.fields.meal_id=123 error.tree.cause.message=timeout
}
