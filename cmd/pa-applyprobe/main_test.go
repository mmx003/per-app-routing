package main

import (
	"context"
	"testing"
)

func TestStaticExitsActiveOnlyWithInterface(t *testing.T) {
	ex := parseExits([]string{"Office=vpn", "Home=", "Bare"})
	got, err := ex.Resolve(context.Background(), []string{"Office", "Home", "Bare", "Unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if e := got["Office"]; !e.Active || e.Iface != "vpn" {
		t.Errorf("Office = %+v", e)
	}
	for _, n := range []string{"Home", "Bare", "Unknown"} {
		if got[n].Active {
			t.Errorf("%s активно без интерфейса: %+v", n, got[n])
		}
	}
}
