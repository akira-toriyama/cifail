package version

import "testing"

func TestCanaryPanics(t *testing.T) {
	if short("0123456789")[7] != '7' {
		t.Fatal("wrong")
	}
}

func TestCanaryVacuousAfterAPanic(t *testing.T) {
	if short("abc") != "abc" {
		t.Fatal("changed")
	}
}

func TestCanaryPanicsOnAGoroutine(t *testing.T) {
	got := make(chan byte)
	go func() { got <- short("0123456789")[7] }()
	if <-got != '7' {
		t.Fatal("wrong")
	}
}

func TestCanaryFixedAfterAPanic(t *testing.T) {
	if got := short("0123456789"); got != "01234567" {
		t.Fatalf("got %q", got)
	}
}
