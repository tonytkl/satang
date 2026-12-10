package utils

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDateRejectsZeroDate(t *testing.T) {
	for _, dateText := range []string{
		"0001-01-01",
		"0001-01-01T00:00:00Z",
	} {
		t.Run(dateText, func(t *testing.T) {
			parsed, err := ParseDate(dateText)

			require.Error(t, err)
			assert.True(t, parsed.IsZero())
		})
	}
}

func TestParseDateAcceptsNonzeroDateFormats(t *testing.T) {
	tests := []struct {
		dateText string
		want     time.Time
	}{
		{
			dateText: "2026-06-01",
			want:     time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			dateText: "2026-06-01T12:30:00Z",
			want:     time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC),
		},
	}
	for _, tt := range tests {
		t.Run(tt.dateText, func(t *testing.T) {
			parsed, err := ParseDate(tt.dateText)

			require.NoError(t, err)
			assert.True(t, tt.want.Equal(parsed))
		})
	}
}
