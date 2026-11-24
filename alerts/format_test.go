package main

import (
	"testing"
	"time"
)

func TestClockDate(t *testing.T) {
	at := time.Unix(1_763_700_000, 0)
	if got, want := clockDate(at), at.Local().Format("Jan 02 15:04 MST"); got != want {
		t.Errorf("clockDate = %q, want %q", got, want)
	}
}

// The next backup is shown in the reader's own time zone and language.
func TestReaderDate(t *testing.T) {
	at := time.Date(2026, 11, 25, 3, 42, 0, 0, time.UTC)
	want := `<tg-time unix="1795578120" format="Dt">` + at.Local().Format("Jan 02, 2006 at 15:04 MST") + `</tg-time>`
	if got := readerDate(at); got != want {
		t.Errorf("readerDate = %q, want %q", got, want)
	}
}
