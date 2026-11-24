package main

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	publicIPURL = "" // tests never ask Cloudflare for the public address
	os.Exit(m.Run())
}
