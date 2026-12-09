//go:build kittest || kitseed

package verified

import (
	"context"
	"testing"
)

func TestMarkForTestMarksWithTheTag(t *testing.T) {
	team, ok := Team(MarkForTest(context.Background(), "ws-a", "a@b", "", []string{"user"}))
	if !ok || team != "ws-a" {
		t.Fatalf("got %q, %v", team, ok)
	}
}
