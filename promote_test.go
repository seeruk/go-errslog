package errslog_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/seeruk/go-errslog"
	"github.com/shoenig/test"
)

func TestPromote(t *testing.T) {
	t.Parallel()

	t.Run("fields left out when nothing is promoted", func(t *testing.T) {
		err := errslog.Wrap(errors.New("timeout"), "query", "meal_id", "meal-1")

		test.MapNotContainsKey(t, logJSON(t, err), "fields")
	})

	t.Run("promoted field logged in fields and in its own error's fields", func(t *testing.T) {
		err := errslog.Wrap(errors.New("timeout"), "query", "meal_id", "meal-1",
			errslog.Promote("search_id", "search-1"),
		)

		logged := logJSON(t, err)

		test.Eq[any](t, map[string]any{"search_id": "search-1"}, logged["fields"])
		test.Eq[any](t, map[string]any{"meal_id": "meal-1", "search_id": "search-1"},
			logged["tree"].(map[string]any)["fields"])
	})

	t.Run("fields promoted by several layers are combined", func(t *testing.T) {
		err := errslog.Wrap(errors.New("timeout"), "query", errslog.Promote("meal_id", "meal-1"))
		err = errslog.Wrap(err, "select", "attempt", 2, errslog.Promote("search_id", "search-1"))

		test.Eq[any](t, map[string]any{"meal_id": "meal-1", "search_id": "search-1"},
			logJSON(t, err)["fields"])
	})

	t.Run("outermost error wins a duplicate key", func(t *testing.T) {
		err := errslog.Wrap(errors.New("timeout"), "query", errslog.Promote("status", "inner"))
		err = errslog.Wrap(err, "select", errslog.Promote("status", "outer"))

		test.Eq[any](t, map[string]any{"status": "outer"}, logJSON(t, err)["fields"])
	})

	t.Run("first joined error wins a duplicate key", func(t *testing.T) {
		err := errors.Join(
			errslog.Wrap(errors.New("timeout"), "jet2", errslog.Promote("partner", "jet2")),
			errslog.Wrap(errors.New("timeout"), "tui", errslog.Promote("partner", "tui"), errslog.Promote("attempt", 2)),
		)

		test.Eq[any](t, map[string]any{"partner": "jet2", "attempt": float64(2)}, logJSON(t, err)["fields"])
	})

	t.Run("fields promoted inside nested joins are collected", func(t *testing.T) {
		test.Eq[any](t, map[string]any{"search_id": "abc", "status_code": float64(503)},
			logJSON(t, searchError())["fields"])
	})

	t.Run("opaque error promotes its own fields but not its causes'", func(t *testing.T) {
		secret := errslog.Wrap(errors.New("bad token"), "load secret", errslog.Promote("token", "hunter2"))
		err := errslog.Wrap(promotingOpaqueError{cause: secret}, "load config")

		logged := logJSON(t, err)

		test.Eq[any](t, map[string]any{"secret_name": "api-key"}, logged["fields"])
		test.StrNotContains(t, mustMarshal(t, logged), "hunter2")
	})

	t.Run("log valuer error's promoted fields are collected", func(t *testing.T) {
		err := errslog.Wrap(promotingValuerError{}, "load meal")

		test.Eq[any](t, map[string]any{"meal_id": "meal-1"}, logJSON(t, err)["fields"])
	})

	t.Run("logged as a plain attribute outside Wrap and With", func(t *testing.T) {
		var output bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{ReplaceAttr: removeTime}))

		logger.Info("searching", errslog.Promote("search_id", "search-1"))

		test.EqOp(t, "level=INFO msg=searching search_id=search-1", strings.TrimSpace(output.String()))
	})

	t.Run("opaque error promoted outside Wrap and With is rendered by the handler", func(t *testing.T) {
		var output bytes.Buffer
		logger := newHandlerLogger(&output)

		logger.Error("failed", errslog.Promote("secret_error", secretError()))

		test.EqOp(t, `level=ERROR msg=failed secret_error.message="cannot resolve secret" `+
			`secret_error.tree.message="cannot resolve secret"`, strings.TrimSpace(output.String()))
		test.StrNotContains(t, output.String(), "hunter2")
	})

	t.Run("opaque error promoted in a group in a field doesn't log its cause", func(t *testing.T) {
		err := errslog.Wrap(errors.New("timeout"), "load",
			slog.Group("upstream", errslog.Promote("secret_error", secretError())))

		test.EqOp(t, `level=ERROR msg="request failed" error.message="load: timeout" `+
			`error.tree.message=load `+
			`error.tree.fields.upstream.secret_error.message="cannot resolve secret" `+
			`error.tree.fields.upstream.secret_error.tree.message="cannot resolve secret" `+
			`error.tree.cause.message=timeout`, logError(err))
		test.StrNotContains(t, mustMarshal(t, logJSON(t, err)), "hunter2")
	})

	t.Run("opaque error promoted in Logger.With is rendered by the handler", func(t *testing.T) {
		var output bytes.Buffer
		logger := newHandlerLogger(&output).With(errslog.Promote("secret_error", secretError()))

		logger.Info("loading")

		test.EqOp(t, `level=INFO msg=loading secret_error.message="cannot resolve secret" `+
			`secret_error.tree.message="cannot resolve secret"`, strings.TrimSpace(output.String()))
		test.StrNotContains(t, output.String(), "hunter2")
	})
}

func secretError() error {
	return opaqueError{opaque: true, cause: errors.New("bad token hunter2")}
}

type promotingOpaqueError struct {
	cause error
}

func (e promotingOpaqueError) Error() string {
	return "cannot resolve secret"
}

func (e promotingOpaqueError) Unwrap() error {
	return e.cause
}

func (e promotingOpaqueError) LogOpaque() bool {
	return true
}

func (e promotingOpaqueError) LogPromotedAttrs() []slog.Attr {
	return []slog.Attr{slog.String("secret_name", "api-key")}
}

type promotingValuerError struct{}

func (promotingValuerError) Error() string {
	return "meal-1 not found"
}

func (promotingValuerError) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("code", 404))
}

func (promotingValuerError) LogPromotedAttrs() []slog.Attr {
	return []slog.Attr{slog.String("meal_id", "meal-1")}
}
