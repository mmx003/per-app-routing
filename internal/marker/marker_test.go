package marker

import "testing"

func TestIsOwnLooksOnlyAtFirstLine(t *testing.T) {
	for in, want := range map[string]bool{
		"":                      false,
		"[Unit]\n":              false,
		Prefix + "x\n":          true,
		Prefix:                  true,
		"\n" + Prefix:           false,
		"[Unit]\n" + Prefix:     false,
		"# per-app-routing:x\n": false,
	} {
		if got := IsOwn([]byte(in)); got != want {
			t.Errorf("IsOwn(%q) = %v, want %v", in, got, want)
		}
	}
}
