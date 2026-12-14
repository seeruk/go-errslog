# go-errslog

Attach structured logging context to errors as they're wrapped, and log it with `log/slog`.

When an error travels up through a few layers (e.g. repository -> service -> request handler),
each layer often knows something useful about what went wrong. Rather than logging at every layer,
or cramming everything into the error message, `errslog` lets each layer optionally attach `slog`
attributes to the error as it's wrapped. The error is then logged once, at the boundary, with the
whole error tree rendered as structured fields.

## Installation

```
go get github.com/seeruk/go-errslog
```

```go
import "github.com/seeruk/go-errslog"
```

The package is named `errslog`. It requires Go 1.26 or later.

## Basic Usage

Create errors with some attributes (using the same key/value rules as `slog.Logger.Log`) using
`New`, wrap errors with a message and some attributes using `Wrap`, or add attributes without
changing the message using `With`:

```go
func queryMeal(ctx context.Context, db *sql.DB, mealID string) (string, error) {
	var name string
	err := db.QueryRowContext(ctx, "SELECT name FROM meals WHERE id = ?", mealID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errslog.New("meal not found", slog.String("meal_id", mealID))
	}
	if err != nil {
		return "", errslog.Wrap(err, "query meal", slog.String("meal_id", mealID))
	}
	return name, nil
}

func selectMeal(ctx context.Context, db *sql.DB, selectionID, mealID string) error {
	if _, err := queryMeal(ctx, db, mealID); err != nil {
		return errslog.Wrap(err, "select meal", slog.String("selection_id", selectionID))
	}
	return nil
}

func sendReceipt(ctx context.Context, send func(context.Context) error, attempt int) error {
	if err := send(ctx); err != nil {
		return errslog.With(err, "attempt", attempt)
	}
	return nil
}
```

`New` returns an error whose `Error()` text is its message, with no cause. It's logged as a
single error with its own message and fields, whereas `errslog.With(errors.New(...), ...)` is
logged as two: one with the fields, wrapping one with the message.

`Wrap` and `With` return `nil` if `err` is `nil`, and the wrapped errors still work with
`errors.Is` and `errors.As` as you'd expect.

To get the structured output, wrap your handler with `errslog.NewHandler`. Any error-valued
attribute will then be rendered as structured fields:

```go
logger := slog.New(errslog.NewHandler(slog.NewTextHandler(os.Stdout, nil)))
```

```go
func handleSelection(ctx context.Context, logger *slog.Logger, db *sql.DB) {
	if err := selectMeal(ctx, db, "selection-789", "meal-123"); err != nil {
		logger.ErrorContext(ctx, "request failed", "error", err)
	}
}
```

If the query fails because the context's deadline passed, this logs (without the `time`
attribute, which is left out of every sample here):

```
level=ERROR msg="request failed" error.message="select meal: query meal: context deadline exceeded" error.tree.message="select meal" error.tree.fields.selection_id=selection-789 error.tree.cause.message="query meal" error.tree.cause.fields.meal_id=meal-123 error.tree.cause.cause.message="context deadline exceeded"
```

### Handler, Attr or Value

There are three ways to have an error rendered. They all render the same output. Errors passed
when logging are only rendered when the record is actually handled. Errors added with
`Logger.With` are rendered when `With` is called if the underlying handler pre-formats its
attributes, as the built-in text and JSON handlers do, even if nothing is ever logged with the
returned logger.

* `errslog.NewHandler(next)` wraps a handler, so that every attribute whose value is an error is
  rendered, whatever its key, inside groups, and in attributes added with `Logger.With`. This is
  the easiest option if you control how the logger is set up.
* `errslog.Attr(err)` returns an attribute with the key `error`, for loggers whose handler isn't
  wrapped: `logger.Error("request failed", errslog.Attr(err))`. It returns an empty attribute,
  which `slog` drops, if `err` is `nil`.
* `errslog.Value(err)` returns a `slog.Value`, for when you want to choose the key yourself:
  `logger.Error("request failed", "upstream_error", errslog.Value(err))`, or
  `slog.Attr{Key: "upstream_error", Value: errslog.Value(err)}`. If `err` is `nil`, it returns
  `slog.AnyValue(nil)`.

### Using with Other Handlers

If you wrap your handler with others as well, such as
[`slogctx`](https://github.com/seeruk/go-slogctx), put `errslog.NewHandler` on the outside, so that
it sees errors first:

```go
logger := slog.New(errslog.NewHandler(
	slogctx.NewHandler(slog.NewTextHandler(os.Stdout, nil), requestIDAttrs),
))
```

Some handlers resolve attributes added with `Logger.With` straight away, as `slogctx` does after
`Logger.WithGroup`. If one of those is on the outside, an error that implements `slog.LogValuer` has
already been replaced with its `LogValue` when it reaches `errslog`, so it isn't rendered.

Errors added by the handlers inside `errslog.NewHandler` (e.g. by a `slogctx` extractor) aren't
rendered either, so pass those to `errslog.Attr` or `errslog.Value` where they're added.

## Output

An error is logged as a group of three attributes, under whatever key it's logged with (`error`
above, but `logger.Error("failed", "upstream_error", err)` works just as well):

* `message`: the whole error's message on one line, built from the message of every error in the
  tree.
* `fields`: the error's promoted fields (see below), gathered from every error in the tree. Left
  out if nothing is promoted.
* `tree`: every error's own message and fields, with its cause under `cause`, or, for errors that
  wrap several errors (e.g. `errors.Join`), its causes under `causes`, indexed by position.

In `message`, the causes of a joined error are separated by `; `, in brackets if anything else is
part of the message, so you can tell which errors were joined:

| Error | `message` |
|---|---|
| `errors.Join(a, b)` | `a; b` |
| `errslog.Wrap(errors.Join(a, b), "fetch")` | `fetch: [a; b]` |
| `errors.Join(errslog.Wrap(a, "fetch"), b)` | `fetch: a; b` |
| `errors.Join(a, errors.Join(b, c))` | `a; [b; c]` |

Only 64 levels of causes are rendered in `tree`. An error 64 levels deep gets a `truncated` field
set to `true` instead of its causes, and its message includes the text of the causes that were
left out: it's the error's whole `Error()` text, or, if it implements `MessageError` (see below)
as errors from `Wrap` do, its own message followed by its causes' `Error()` text. So `message`
still ends with the root cause. Opaque errors' text is still kept out of it (see
[Sensitive Causes](#sensitive-causes)).

Errors in an error's fields, including promoted fields and errors inside groups, are rendered the
same way as the error itself, as a group of `message`, `fields` and `tree`. Errors nested in each
other's fields (an error can even contain itself) are only rendered 8 levels deep, and at most
256 of them for each error that's logged. Beyond that, they're logged as a group with just the
message `<redacted: too deep>`.

## Promoted Fields

Fields in `tree` sit at a different path depending on how deeply their error was wrapped, which
makes them hard to search, group or alert on. Fields marked with `errslog.Promote` are also logged
in `fields`, which has the same path however deeply the error is wrapped:

```go
func fetchOffers(ctx context.Context, fetch func(context.Context) error, searchID string, attempt int) error {
	if err := fetch(ctx); err != nil {
		return errslog.Wrap(err, "fetching offers", "attempt", attempt, errslog.Promote("search_id", searchID))
	}
	return nil
}
```

If `fetch` fails with `timeout` on the third attempt of `search-1`, logging the error with
`logger.Error("search failed", "error", err)` gives:

```
level=ERROR msg="search failed" error.message="fetching offers: timeout" error.fields.search_id=search-1 error.tree.message="fetching offers" error.tree.fields.attempt=3 error.tree.fields.search_id=search-1 error.tree.cause.message=timeout
```

* Promoted fields stay in their own error's fields in `tree` too.
* If several errors promote the same key, the outermost error wins. The causes of a joined error
  are visited in order, so promote fields that vary between them (e.g. which partner failed) with
  care: only one value is kept in `fields`.
* Because the paths follow the attribute's key, using the same key for the same kind of error
  (e.g. `error`) keeps searches and alerts working across call sites.
* Anywhere other than `New`, `Wrap` or `With`, an attribute made with `errslog.Promote` is logged
  as if it had been made with `slog.Any`. An error in it is still rendered by `errslog.NewHandler`,
  or in the fields of an error, so opaque errors' causes stay out of the logs.

## Custom Errors

Custom error types can control how they're logged by implementing any of these optional
interfaces:

* `AttrsError` (`LogAttrs() []slog.Attr`): Adds structured fields to the error.
* `MessageError` (`LogMessage() string`): Logs this message instead of the `Error()` text. This is
  handy for keeping a fixed message that's easy to search for, with the details moved into fields.
  Returning an empty string logs no message at all.
* `PromotedAttrsError` (`LogPromotedAttrs() []slog.Attr`): Fields to also log in the whole error's
  `fields`. Return them from `LogAttrs` as well, so the error's own fields stay complete.

```go
type mealNotFoundError struct {
	mealID string
}

func (e mealNotFoundError) Error() string {
	return "meal " + e.mealID + " not found"
}

func (e mealNotFoundError) LogMessage() string {
	return "meal not found"
}

func (e mealNotFoundError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.String("meal_id", e.mealID)}
}
```

Logging `mealNotFoundError{mealID: "meal-1"}` with `logger.Error("failed", "error", err)` gives:

```
level=ERROR msg=failed error.message="meal not found" error.tree.message="meal not found" error.tree.fields.meal_id=meal-1
```

Errors returned by `New`, `Wrap` and `With` implement all three.

## Other Errors

`errslog` works with errors from anywhere, not just its own:

* Errors wrapped with `fmt.Errorf("...: %w", err)` don't repeat their cause's text in the tree, so
  `select meal: query meal: timeout` is logged as `error.tree.message="select meal"`, then
  `error.tree.cause.message="query meal"`, and so on. The same goes for `errors.Join`, where only
  the `causes` are logged. This relies on the causes' text following those conventions, so it
  can't be cut out of:
  * `fmt.Errorf` with `%w` anywhere but the end, e.g. `fmt.Errorf("retry %w later", err)`.
  * `fmt.Errorf` with several `%w` verbs, e.g. `fmt.Errorf("%w: %w", a, b)`, which is logged with
    `message` `a: b: [a; b]`.
  * Custom errors that wrap several errors (`Unwrap() []error`) whose `Error()` text isn't their
    causes' text separated by newlines.

  These errors' whole `Error()` text is logged as their own message, so their causes' text appears
  twice in `message`. Put a single `%w` at the end, or use an error type that implements
  `MessageError`.
* Errors that implement `slog.LogValuer` are logged in the tree using their own `LogValue` method,
  as they would be without `errslog`. Their causes aren't logged, and their `Error()` text isn't
  used in `message`, even where an error wrapping them logs its whole `Error()` text; if their
  `LogValue` is a string, that's used instead. If an error implements `slog.LogValuer` as well as
  `MessageError` or `AttrsError`, `errslog`'s interfaces are used instead.
* A nil pointer returned as an error is logged by its `Error()` text alone, as its other methods
  may dereference it. If `Error()` panics, it's logged as `<nil>`, as `fmt` would print it. An
  error whose `Error()` method panics otherwise is logged as `!PANIC: ` followed by the panic's
  value.
* Error-valued attributes are only rendered as a tree if they're errors when they're logged. A
  value that only becomes an error once it's resolved (e.g. a `slog.LogValuer` that returns an
  error) is logged as-is.

## Sensitive Causes

Sometimes an error wraps something that shouldn't end up in your logs, like an error from a secret
provider. Errors can implement `OpaqueError` (`LogOpaque() bool`) to stop `errslog` from logging
anything they wrap, in `message`, `fields` or `tree`. The error's own message and fields
(including promoted ones) are still logged, and the wrapped errors are still available through
`errors.Is` and `errors.As`:

```go
type secretError struct {
	cause error
}

func (e secretError) Error() string   { return "cannot fetch secret: " + e.cause.Error() }
func (e secretError) Unwrap() error   { return e.cause }
func (e secretError) LogOpaque() bool { return true }
```

Logging `errslog.Wrap(secretError{cause: errors.New("token hunter2 rejected")}, "load config")`
with `logger.Error("failed", "error", err)` gives:

```
level=ERROR msg=failed error.message="load config: cannot fetch secret" error.tree.message="load config" error.tree.cause.message="cannot fetch secret"
```

The cause's text is only cut out of an opaque error's own message where it follows the usual
conventions: at the end after `: ` (as above, and as with `fmt.Errorf("...: %w", err)`), as the
whole message, or, for errors that wrap several errors, as the whole message with the causes
separated by newlines (as with `errors.Join`). Anywhere else, it's logged. If an opaque error's
`Error()` text can't follow those conventions, it shouldn't include its causes' text at all.

Errors that wrap an opaque error don't have to follow those conventions. Where `errslog` logs the
whole `Error()` text of an error that wraps one, e.g. `fmt.Errorf("%w: %w", ErrConfig, err)`,
`fmt.Errorf("retry %w later", err)` or an error at the depth limit, the opaque error's `Error()`
text in it is replaced with the opaque error's own message. Logging
`fmt.Errorf("retry %w later", secretError{cause: errors.New("token hunter2 rejected")})` gives:

```
level=ERROR msg=failed error.message="retry cannot fetch secret later: cannot fetch secret" error.tree.message="retry cannot fetch secret later" error.tree.cause.message="cannot fetch secret"
```

An error at the depth limit whose causes go another 64 levels deeper can't be checked, so its whole
`Error()` text is logged as `<redacted: too deep>` instead. If it implements `MessageError`, its
own message is still logged, followed by `: <redacted: too deep>`.

This relies on the errors that wrap an opaque error including its `Error()` text unchanged, as
`fmt.Errorf` and `errors.Join` do. An error that changes it (e.g. by quoting it with `%q`), or
whose `LogMessage` includes it, can still leak it.

## License

MIT, see [LICENSE](LICENSE).
