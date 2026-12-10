//go:build !kittest

package sqlitex

import "database/sql/driver"

type queryObserver struct{}

func (*queryObserver) record(string, []driver.NamedValue)  {}
func (*queryObserver) recordValues(string, []driver.Value) {}
