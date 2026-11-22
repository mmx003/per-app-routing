package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

func TestSumIsSha256HexOrNoneAndValidExpectAcceptsExactlyThose(t *testing.T) {
	data := []byte("groups: {}\n")
	want := fmt.Sprintf("%x", sha256.Sum256(data))
	if got := Sum(data, true); got != want {
		t.Fatalf("Sum = %q, want %q", got, want)
	}
	if got := Sum(data, false); got != NoFile || NoFile != "none" {
		t.Fatalf("Sum без файла = %q", got)
	}
	for _, ok := range []string{NoFile, "NONE", want, strings.ToUpper(want)} {
		if !ValidExpect(ok) {
			t.Errorf("%q отвергнуто", ok)
		}
	}
	for _, bad := range []string{"", "x", want[:63], want + "0", "none ", "nonee", strings.Repeat("g", 64)} {
		if ValidExpect(bad) {
			t.Errorf("%q принято", bad)
		}
	}
}

func TestIOErrorKeepsTheCauseForErrorsIsAtEveryReadStep(t *testing.T) {
	err := ioError("c.yaml", fs.ErrPermission)
	if !errors.Is(err, fs.ErrPermission) || err.Path != "c.yaml" {
		t.Fatalf("%+v", err)
	}
}
