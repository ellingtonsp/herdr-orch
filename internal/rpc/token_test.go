package rpc

import (
	"slices"
	"testing"
)

func TestWithoutTokenDropsOnlyTheTokenFile(t *testing.T) {
	got := WithoutToken([]string{"PATH=/bin", TokenFileEnv + "=/x/owner.token", "HORCH_AS=w1:p1", "HORCH_TOKEN_FILE_NOTE=kept"})
	if !slices.Equal(got, []string{"PATH=/bin", "HORCH_AS=w1:p1", "HORCH_TOKEN_FILE_NOTE=kept"}) {
		t.Fatalf("env: %v", got)
	}
}
