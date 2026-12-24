package version

import (
	"fmt"
	"testing"
	"time"
)

func TestCanaryVacuousBeforeAHang(t *testing.T) {
	fmt.Print("progress...")
	if short("abc") != "abc" {
		t.Fatal("changed")
	}
}

func TestCanaryHangs(t *testing.T) {
	for len(short("0123456789")) != 8 {
		time.Sleep(time.Millisecond)
	}
}

func TestCanaryVacuousAfterAHang(t *testing.T) {
	if short("abc") != "abc" {
		t.Fatal("changed")
	}
}

func TestCanaryFixedWithAnOpenLine(t *testing.T) {
	fmt.Print("progress...")
	if got := short("0123456789"); got != "01234567" {
		t.Errorf("got %q", got)
	}
	fmt.Print("progress...")
}
