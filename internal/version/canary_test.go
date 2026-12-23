package version

import (
	"testing"
	"time"
)

func TestCanaryLeavesAGoroutine(t *testing.T) {
	go func() {
		time.Sleep(100 * time.Millisecond)
		panic("left behind")
	}()
}

func TestCanaryVacuousBesideAGoroutine(t *testing.T) {
	time.Sleep(2 * time.Second)
	if short("abc") != "abc" {
		t.Fatal("changed")
	}
}
