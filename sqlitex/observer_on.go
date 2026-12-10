//go:build kittest

package sqlitex

import (
	"database/sql"
	"database/sql/driver"
	"sync/atomic"
	"weak"

	"github.com/uppertoe/vps-app-kit/internal/querycapture"
)

type queryEndpoint struct {
	binding *querycapture.Binding
	team    string
}
type queryObserver struct{ endpoint atomic.Pointer[queryEndpoint] }

// BindTestQueries connects an existing registered database to Circuit's test
// recorder. Binding cannot be constructed by a consumer outside Circuit.
func BindTestQueries(db *sql.DB, binding *querycapture.Binding, team string) (func(), error) {
	if db == nil || binding == nil {
		return nil, querycapture.ErrInput
	}
	v, ok := opened.Load(weak.Make(db))
	if !ok {
		return nil, querycapture.ErrInput
	}
	hook := &v.(*txState).observer
	ep := &queryEndpoint{binding, team}
	if !hook.endpoint.CompareAndSwap(nil, ep) {
		return nil, querycapture.ErrBusy
	}
	return func() { hook.endpoint.CompareAndSwap(ep, nil) }, nil
}

func (o *queryObserver) record(q string, args []driver.NamedValue) {
	if ep := o.endpoint.Load(); ep != nil {
		if s := ep.binding.Active.Load(); s != nil {
			s.Record(ep.team, q, args)
		}
	}
}
func (o *queryObserver) recordValues(q string, args []driver.Value) {
	ep := o.endpoint.Load()
	if ep == nil {
		return
	}
	s := ep.binding.Active.Load()
	if s == nil {
		return
	}
	if len(args) > querycapture.MaxArguments {
		s.Overflow()
		return
	}
	named := make([]driver.NamedValue, len(args))
	for i, v := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	s.Record(ep.team, q, named)
}
