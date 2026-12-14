package errslog_test

import (
	"errors"
	"testing"

	"github.com/seeruk/go-errslog"
	"github.com/shoenig/test"
)

func TestWholeMessage(t *testing.T) {
	t.Parallel()

	a, b, c := errors.New("a"), errors.New("b"), errors.New("c")

	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "single error",
			err:  a,
			want: "a",
		},
		{
			name: "wrapped",
			err:  errslog.Wrap(errslog.Wrap(a, "query"), "select"),
			want: "select: query: a",
		},
		{
			name: "no message of its own",
			err:  errslog.Wrap(errslog.With(a, "attempt", 1), "select"),
			want: "select: a",
		},
		{
			name: "join",
			err:  errors.Join(a, b),
			want: "a; b",
		},
		{
			name: "join inside a wrapper",
			err:  errslog.Wrap(errors.Join(a, b), "fetch"),
			want: "fetch: [a; b]",
		},
		{
			name: "join of a wrapper",
			err:  errors.Join(errslog.Wrap(a, "fetch"), b),
			want: "fetch: a; b",
		},
		{
			name: "join inside a join",
			err:  errors.Join(a, errors.Join(b, c)),
			want: "a; [b; c]",
		},
		{
			name: "join with a single non-nil error",
			err:  errslog.Wrap(errors.Join(nil, a), "fetch"),
			want: "fetch: a",
		},
		{
			name: "join inside a wrapper with no message of its own",
			err:  errslog.Wrap(errslog.With(errors.Join(a, b), "attempt", 1), "fetch"),
			want: "fetch: [a; b]",
		},
		{
			name: "nested joins",
			err:  searchError(),
			want: "searching: [jet2: [flights: unexpected status; hotels: context deadline exceeded]; " +
				"tui: context deadline exceeded]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			test.Eq[any](t, tt.want, logJSON(t, tt.err)["message"])
		})
	}
}
