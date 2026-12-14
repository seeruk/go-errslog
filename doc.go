// Package errslog attaches structured logging context to errors as they're wrapped, and logs it
// with log/slog.
//
// Errors can be created with attributes with [New]. Each layer an error travels up through can
// add a message and attributes to it with [Wrap], or just attributes with [With]. The wrapped
// errors still work with errors.Is and errors.As:
//
//	err := errslog.Wrap(context.DeadlineExceeded, "query meal", "meal_id", "meal-1",
//		errslog.Promote("search_id", "search-1"))
//	err = errslog.Wrap(err, "select meal", "selection_id", "selection-1")
//
// The error is then logged once, at the boundary. Wrap the logger's handler with [NewHandler] to
// render every error-valued attribute, whatever its key:
//
//	logger := slog.New(errslog.NewHandler(slog.NewJSONHandler(os.Stdout, nil)))
//	logger.Error("request failed", "error", err)
//
// Where the handler isn't wrapped, use [Attr] (for the key "error") or [Value] (for any key):
//
//	logger.Error("request failed", errslog.Attr(err))
//	logger.Error("request failed", "upstream_error", errslog.Value(err))
//
// Either way, the error is logged as a group of the whole error's message, its promoted fields,
// and a tree of every error's own message and fields:
//
//	"error": {
//	  "message": "select meal: query meal: context deadline exceeded",
//	  "fields": {"search_id": "search-1"},
//	  "tree": {
//	    "message": "select meal",
//	    "fields": {"selection_id": "selection-1"},
//	    "cause": {
//	      "message": "query meal",
//	      "fields": {"meal_id": "meal-1", "search_id": "search-1"},
//	      "cause": {"message": "context deadline exceeded"}
//	    }
//	  }
//	}
//
// Attributes marked with [Promote] are also logged in "fields", which has the same path however
// deeply the error is wrapped. Errors in an error's attributes are rendered the same way as the
// error itself. Errors from anywhere can be logged, including those made with fmt.Errorf and
// errors.Join, and custom errors can control how they're logged by implementing [MessageError],
// [AttrsError] or [PromotedAttrsError]. Errors that wrap sensitive errors, e.g. from a secret
// provider, can implement [OpaqueError] to keep them out of the logs.
package errslog
