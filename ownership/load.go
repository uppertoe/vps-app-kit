package ownership

import "github.com/uppertoe/vps-app-kit/sqlitex"

// LoadSnapshot is a numbers-only reading of a live policy's shared database
// and, in file mode, its team databases. ProcessBusyRetries includes all users
// of RetryBusy in the process. Lifetime identifies this sampling lifetime and
// is encoded as small integers even in JSON. It is not an access credential.
type LoadSnapshot struct {
	sqlitex.LoadTotals
	ProcessBusyRetries int64
	Lifetime           [16]byte
}

// LoadCounters samples cumulative handle-local totals and the process counter
// once. Compare non-overlapping readings only while the same policy and its
// shared database are alive and both samples are available with equal Lifetime.
// With concurrent traffic the fields can be read at slightly different times.
// The legacy longest transaction and WAL size remain single-handle measurements.
func (p *Policy) LoadCounters() (LoadSnapshot, bool) {
	totals, ok := sqlitex.ReadLoadTotals(p.db)
	if !ok {
		return LoadSnapshot{}, false
	}
	if p.store != nil {
		teams, ok := p.store.LoadTotals()
		if !ok {
			return LoadSnapshot{}, false
		}
		totals.Add(teams)
	}
	return LoadSnapshot{LoadTotals: totals, ProcessBusyRetries: sqlitex.ProcessBusyRetries(), Lifetime: p.loadLifetime}, true
}
