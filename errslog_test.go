package errslog_test

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/seeruk/go-errslog"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("uses the message as its Error text and has no cause", func(t *testing.T) {
		err := errslog.New("meal not found", "meal_id", "meal-123")

		test.EqError(t, err, "meal not found")
		test.Nil(t, errors.Unwrap(err))
	})

	t.Run("logs its message and fields in a single node", func(t *testing.T) {
		err := errslog.New("meal not found", "meal_id", "meal-123",
			errslog.Promote("search_id", "search-1"),
		)

		test.EqOp(t, `level=ERROR msg="request failed" error.message="meal not found" `+
			`error.fields.search_id=search-1 error.tree.message="meal not found" `+
			`error.tree.fields.meal_id=meal-123 error.tree.fields.search_id=search-1`, logError(err))
	})

	t.Run("logs no message in its node when the message is empty", func(t *testing.T) {
		err := errslog.New("", "meal_id", "meal-123")

		test.EqOp(t, `level=ERROR msg="request failed" error.message="" `+
			`error.tree.fields.meal_id=meal-123`, logError(err))
	})

	t.Run("keeps its message when wrapped", func(t *testing.T) {
		err := errslog.Wrap(errslog.New("meal not found"), "select meal")

		test.EqError(t, err, "select meal: meal not found")
		test.EqOp(t, `level=ERROR msg="request failed" error.message="select meal: meal not found" `+
			`error.tree.message="select meal" error.tree.cause.message="meal not found"`, logError(err))
	})

	t.Run("can be matched with errors.Is", func(t *testing.T) {
		notFound := errslog.New("meal not found")
		err := errslog.Wrap(notFound, "select meal")

		test.ErrorIs(t, err, notFound)
		test.False(t, errors.Is(err, errslog.New("meal not found")))
	})
}

func TestWrap(t *testing.T) {
	t.Parallel()

	t.Run("prefixes the cause's message and keeps the cause", func(t *testing.T) {
		cause := errors.New("request timed out")
		err := errslog.Wrap(cause, "query meal",
			"meal_id", "meal-123",
		)

		must.NotNil(t, err)
		test.EqError(t, err, "query meal: request timed out")
		test.True(t, errors.Is(err, cause))
	})

	t.Run("returns nil for a nil error", func(t *testing.T) {
		test.Nil(t, errslog.Wrap(nil, "query meal"))
	})
}

func TestWith(t *testing.T) {
	t.Parallel()

	t.Run("keeps the cause's message and the cause", func(t *testing.T) {
		cause := errors.New("request timed out")
		err := errslog.With(cause, "meal_id", "meal-123")

		must.NotNil(t, err)
		test.EqError(t, err, "request timed out")
		test.True(t, errors.Is(err, cause))
	})

	t.Run("copies its arguments", func(t *testing.T) {
		args := []any{slog.String("meal_id", "meal-123")}
		err := errslog.With(errors.New("request timed out"), args...)
		args[0] = slog.String("meal_id", "changed")

		output := logError(err)

		test.StrContains(t, output, "error.tree.fields.meal_id=meal-123")
		test.StrNotContains(t, output, "changed")
	})

	t.Run("accepts attributes mixed with key-value pairs", func(t *testing.T) {
		err := errslog.With(errors.New("request timed out"),
			slog.String("meal_id", "meal-123"),
			"attempt", 2,
		)

		output := logError(err)

		test.StrContains(t, output, "error.tree.fields.meal_id=meal-123")
		test.StrContains(t, output, "error.tree.fields.attempt=2")
	})

	t.Run("logs invalid arguments under !BADKEY", func(t *testing.T) {
		err := errslog.With(errors.New("request timed out"),
			"meal_id", "meal-123",
			12,
			"orphaned",
		)

		output := logError(err)

		test.StrContains(t, output, "error.tree.fields.meal_id=meal-123")
		test.StrContains(t, output, "error.tree.fields.!BADKEY=12")
		test.StrContains(t, output, "error.tree.fields.!BADKEY=orphaned")
	})

	t.Run("returns nil for a nil error", func(t *testing.T) {
		test.Nil(t, errslog.With(nil))
	})
}

func TestAttr(t *testing.T) {
	t.Parallel()

	t.Run("uses the error key", func(t *testing.T) {
		test.EqOp(t, "error", errslog.Attr(errors.New("timeout")).Key)
	})

	t.Run("returns an empty attribute for a nil error", func(t *testing.T) {
		attr := errslog.Attr(nil)
		test.True(t, attr.Equal(slog.Attr{}))
	})
}

func TestValue(t *testing.T) {
	t.Parallel()

	t.Run("renders only when resolved", func(t *testing.T) {
		var err countingError
		value := errslog.Value(&err)

		test.Zero(t, err.calls)
		value.Resolve()
		test.One(t, err.calls)
	})

	t.Run("renders a nil error as nil", func(t *testing.T) {
		value := errslog.Value(nil).Resolve()

		test.EqOp(t, slog.KindAny, value.Kind())
		test.Nil(t, value.Any())
	})

	t.Run("can be used as an attribute's value", func(t *testing.T) {
		attr := slog.Attr{Key: "upstream_error", Value: errslog.Value(errors.New("timeout"))}

		var output bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{ReplaceAttr: removeTime}))
		logger.LogAttrs(t.Context(), slog.LevelError, "failed", attr)

		test.EqOp(t, "level=ERROR msg=failed upstream_error.message=timeout upstream_error.tree.message=timeout",
			strings.TrimSpace(output.String()))
	})
}

func BenchmarkWrap(b *testing.B) {
	cause := errors.New("timeout")

	b.ReportAllocs()
	for b.Loop() {
		_ = errslog.Wrap(cause, "query meal",
			"meal_id", "meal-123",
			"attempt", 3,
			slog.Duration("elapsed", 1500*time.Millisecond),
		)
	}
}

func ExampleAttr() {
	err := errslog.Wrap(errors.New("timeout"), "query",
		"meal_id", "123",
	)

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	}))

	logger.Error("failed", errslog.Attr(err))

	// Output:
	// level=ERROR msg=failed error.message="query: timeout" error.tree.message=query error.tree.fields.meal_id=123 error.tree.cause.message=timeout
}

type countingError struct {
	calls int
}

func (e *countingError) Error() string {
	e.calls++
	return "failure"
}
