package main

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if err := os.Setenv("ENVIRONMENT", "local"); err != nil {
		panic(err)
	}
	if err := os.Setenv("LOCAL_USER_ID", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
