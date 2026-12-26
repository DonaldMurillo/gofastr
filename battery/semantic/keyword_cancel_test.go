package semantic

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPgKeywordSearchReportsCancelWhenEveryTermIsSkipped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (pgKeyword{}).Search(ctx, strings.Repeat("a", maxTSQueryLexemeBytes+1), 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("Search = %v, want context.Canceled", err)
	}
}
