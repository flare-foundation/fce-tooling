package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestTeeStatus(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "production", teeStatus(2))
	assert.Equal(t, "suspended", teeStatus(3))
	assert.Equal(t, "8", teeStatus(8))
}

func TestUnixTime(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "none", unixTime(0))
	assert.Equal(t, "2026-12-08T17:51:16Z", unixTime(uint64(time.Date(2026, 12, 8, 17, 51, 16, 0, time.UTC).Unix())))
}
