package errslog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/seeruk/go-errslog"
	"github.com/shoenig/test/must"
)

// logError logs err with errslog.Attr and a text handler, and returns the output without its time.
func logError(err error) string {
	var output bytes.Buffer
	handler := slog.NewTextHandler(&output, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	})
	logger := slog.New(handler)

	logger.Error("request failed", errslog.Attr(err))

	return strings.TrimSpace(output.String())
}

// logJSON logs err with a JSON handler, and returns the decoded "error" attribute.
func logJSON(t *testing.T, err error) map[string]any {
	t.Helper()

	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	logger.Error("failed", errslog.Attr(err))

	var record map[string]any
	must.NoError(t, json.Unmarshal(output.Bytes(), &record))

	logged, ok := record["error"].(map[string]any)
	must.True(t, ok)

	return logged
}

func newHandlerLogger(output *bytes.Buffer) *slog.Logger {
	next := slog.NewTextHandler(output, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	})

	return slog.New(errslog.NewHandler(next))
}

func removeTime(_ []string, attr slog.Attr) slog.Attr {
	if attr.Key == slog.TimeKey {
		return slog.Attr{}
	}

	return attr
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()

	bs, err := json.Marshal(v)
	must.NoError(t, err)

	return string(bs)
}

func testError() error {
	return errslog.Wrap(errors.New("timeout"), "query", "meal_id", "meal-123",
		errslog.Promote("request_id", "req-1"),
	)
}

// searchError returns a search across two partners, where one partner's search is itself split
// into two requests.
func searchError() error {
	return errslog.Wrap(errors.Join(
		errslog.Wrap(errors.Join(
			errslog.Wrap(errors.New("unexpected status"), "flights", errslog.Promote("status_code", 503)),
			errslog.Wrap(context.DeadlineExceeded, "hotels"),
		), "jet2"),
		errslog.Wrap(context.DeadlineExceeded, "tui"),
	), "searching", errslog.Promote("search_id", "abc"))
}
