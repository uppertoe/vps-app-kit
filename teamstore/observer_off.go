//go:build !kittest

package teamstore

import "context"

type queryObserver struct{}

func (*queryObserver) bind(*handle) error { return nil }
func (*queryObserver) invalidate(string)  {}

func analyzingTestQueries(context.Context) bool { return false }
