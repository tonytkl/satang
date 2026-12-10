package utils

import (
	"errors"
	"time"
)

func ParseDate(dateText string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, dateText)
	if err != nil {
		parsed, err = time.Parse("2006-01-02", dateText)
	}
	if err != nil {
		return time.Time{}, err
	}
	if parsed.IsZero() {
		return time.Time{}, errors.New("date must not be zero")
	}
	return parsed, nil
}
