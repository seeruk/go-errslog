package errslog_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/seeruk/go-errslog"
)

func ExampleNew() {
	// New makes an error with fields of its own, logged in a single node of the tree.
	err := errslog.New("meal not found", "meal_id", "meal-1")
	err = errslog.Wrap(err, "select meal", "selection_id", "selection-1")

	fmt.Println(err)

	logger := slog.New(errslog.NewHandler(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	})))
	logger.Error("request failed", "error", err)

	// Output:
	// select meal: meal not found
	// level=ERROR msg="request failed" error.message="select meal: meal not found" error.tree.message="select meal" error.tree.fields.selection_id=selection-1 error.tree.cause.message="meal not found" error.tree.cause.fields.meal_id=meal-1
}

func ExampleWrap() {
	// Each layer adds its own message and fields as the error travels up.
	queryMeal := func(mealID string) error {
		return errslog.Wrap(context.DeadlineExceeded, "query meal",
			slog.String("meal_id", mealID),
			slog.String("table", "meals"),
		)
	}
	selectMeal := func(selectionID string, mealID string) error {
		if err := queryMeal(mealID); err != nil {
			return errslog.Wrap(err, "select meal", slog.String("selection_id", selectionID))
		}
		return nil
	}

	err := selectMeal("selection-1", "meal-1")

	// The original error can still be found, so callers can classify it as usual.
	fmt.Println(err)
	fmt.Println(errors.Is(err, context.DeadlineExceeded))

	// The whole message and the full error tree are logged once, at the boundary.
	logger := slog.New(errslog.NewHandler(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	})))
	logger.Error("request failed", "error", err)

	// Output:
	// select meal: query meal: context deadline exceeded
	// true
	// level=ERROR msg="request failed" error.message="select meal: query meal: context deadline exceeded" error.tree.message="select meal" error.tree.fields.selection_id=selection-1 error.tree.cause.message="query meal" error.tree.cause.fields.meal_id=meal-1 error.tree.cause.fields.table=meals error.tree.cause.cause.message="context deadline exceeded"
}

func ExamplePromote() {
	// Promoted fields are also logged in the "fields" of the whole error, so they have the same
	// path however deeply the error is wrapped, and can be searched, grouped and alerted on.
	err := errslog.Wrap(context.DeadlineExceeded, "query meal", "meal_id", "meal-1",
		errslog.Promote("search_id", "search-1"),
	)
	err = errslog.Wrap(err, "select meal", "selection_id", "selection-1")

	logger := slog.New(errslog.NewHandler(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	})))
	logger.Error("request failed", "error", err)

	// Output:
	// level=ERROR msg="request failed" error.message="select meal: query meal: context deadline exceeded" error.fields.search_id=search-1 error.tree.message="select meal" error.tree.fields.selection_id=selection-1 error.tree.cause.message="query meal" error.tree.cause.fields.meal_id=meal-1 error.tree.cause.fields.search_id=search-1 error.tree.cause.cause.message="context deadline exceeded"
}

func ExampleWith() {
	err := errslog.With(errors.New("connection refused"), "attempt", 3)

	// With doesn't change the error message.
	fmt.Println(err)

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	}))
	logger.Error("failed", errslog.Attr(err))

	// Output:
	// connection refused
	// level=ERROR msg=failed error.message="connection refused" error.tree.fields.attempt=3 error.tree.cause.message="connection refused"
}

// invalidQuantityError only adds fields when logged. Its message comes from Error, as usual.
type invalidQuantityError struct {
	quantity int
}

func (e invalidQuantityError) Error() string {
	return "invalid quantity"
}

func (e invalidQuantityError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.Int("quantity", e.quantity)}
}

func ExampleAttrsError() {
	var err error = invalidQuantityError{quantity: -1}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	}))
	logger.Error("failed", errslog.Attr(err))

	// Output:
	// level=ERROR msg=failed error.message="invalid quantity" error.tree.message="invalid quantity" error.tree.fields.quantity=-1
}

// mealNotFoundError logs a fixed message instead of its Error text, and moves the meal ID into a
// field, which keeps the message easy to search and group by.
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

func ExampleMessageError() {
	var err error = mealNotFoundError{mealID: "meal-1"}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	}))
	logger.Error("failed", errslog.Attr(err))

	// Output:
	// level=ERROR msg=failed error.message="meal not found" error.tree.message="meal not found" error.tree.fields.meal_id=meal-1
}

func ExampleValue_joined() {
	// Errors joined with errors.Join are rendered in the tree under "causes", indexed by position.
	// In the whole message, their messages are separated by "; ", and put in brackets if anything
	// else is part of the message.
	err := errors.Join(
		errslog.Wrap(errors.New("timeout"), "load meal", "meal_id", "meal-1"),
		errslog.Wrap(errors.New("not found"), "load meal", "meal_id", "meal-2"),
	)
	err = errslog.Wrap(err, "load menu")

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: removeTime,
	}))
	logger.Error("failed", "error", errslog.Value(err))

	// Output:
	// level=ERROR msg=failed error.message="load menu: [load meal: timeout; load meal: not found]" error.tree.message="load menu" error.tree.cause.causes.0.message="load meal" error.tree.cause.causes.0.fields.meal_id=meal-1 error.tree.cause.causes.0.cause.message=timeout error.tree.cause.causes.1.message="load meal" error.tree.cause.causes.1.fields.meal_id=meal-2 error.tree.cause.causes.1.cause.message="not found"
}
