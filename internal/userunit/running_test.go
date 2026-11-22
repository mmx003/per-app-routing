package userunit

import (
	"context"
	"errors"
	"slices"
	"testing"

	"per-app-routing/internal/appbind"
)

func TestRunningOutsideNamesUnitsOutsideOwnerSliceOnly(t *testing.T) {
	want := map[string]appbind.Dir{
		"app-paapp-.scope.d":   {Name: "app-paapp-.scope.d", Group: "vpn", App: "paapp"},
		"app-other-.scope.d":   {Name: "app-other-.scope.d", Group: "vpn", App: "other"},
		"app-guarded-.scope.d": {Name: "app-guarded-.scope.d", Group: "safe", App: "guarded"},
	}
	var asked []UnitPrefix
	units := func(_ context.Context, ps []UnitPrefix) ([]UnitSlice, error) {
		asked = ps
		return []UnitSlice{
			{Name: "app-paapp-1.scope", Prefix: UnitPrefix{Prefix: "app-paapp-", Type: "scope"}, Slice: "app.slice"},
			{Name: "app-other-2.scope", Prefix: UnitPrefix{Prefix: "app-other-", Type: "scope"}, Slice: "vpn.slice"},
		}, nil
	}
	got, err := RunningOutside(context.Background(), units, want, map[string]bool{"safe": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (Outside{Group: "vpn", App: "paapp", Unit: "app-paapp-1.scope"}) {
		t.Fatalf("got %+v, want один юнит paapp вне vpn.slice", got)
	}
	if slices.ContainsFunc(asked, func(p UnitPrefix) bool { return p.Prefix == "app-guarded-" }) {
		t.Fatalf("опрошена защищённая группа: %v", asked)
	}
}

func TestRunningOutsideNoQueryWhenNothingWantedAndErrorPassesThrough(t *testing.T) {
	called := false
	units := func(context.Context, []UnitPrefix) ([]UnitSlice, error) { called = true; return nil, nil }
	if got, err := RunningOutside(context.Background(), units, map[string]appbind.Dir{"app-x-.scope.d": {Group: "g"}}, map[string]bool{"g": true}); err != nil || got != nil || called {
		t.Fatalf("got=%v err=%v called=%v, want без обращения к менеджеру", got, err, called)
	}
	boom := errors.New("менеджер молчит")
	_, err := RunningOutside(context.Background(), func(context.Context, []UnitPrefix) ([]UnitSlice, error) { return nil, boom }, map[string]appbind.Dir{"app-x-.scope.d": {Group: "g", App: "x"}}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}
