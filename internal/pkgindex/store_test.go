package pkgindex

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Spec 7.7 "Pagination" and Spec 10.4.2 (plumbline_db_errors_total): only
// the query_canceled end of a statement of SearchUsages whose cancel
// cancelRest sent counts as an end on purpose; each other error, and the
// end of a statement without the mark, is an error.
func TestCanceledOnPurpose(t *testing.T) {
	marked := func(sent bool) context.Context {
		c := new(atomic.Bool)
		c.Store(sent)
		return context.WithValue(context.Background(), canceledKey{}, c)
	}
	canceled := &pgconn.PgError{Code: "57014"}
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"cancel sent", marked(true), canceled, true},
		{"cancel sent, wrapped error", marked(true), fmt.Errorf("x: %w", canceled), true},
		{"cancel sent, other SQLSTATE", marked(true), &pgconn.PgError{Code: "57P01"}, false},
		{"cancel sent, no error", marked(true), nil, false},
		{"cancel sent, client error", marked(true), errors.New("can't scan"), false},
		{"no cancel sent", marked(false), canceled, false},
		{"another statement", context.Background(), canceled, false},
	} {
		if got := CanceledOnPurpose(c.ctx, c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
