package userunit

import (
	"context"
	"maps"
	"slices"

	"per-app-routing/internal/appbind"
)

// Outside - работающий юнит приложения набора вне slice его группы: drop-in действует только на новые юниты.
type Outside struct{ Group, App, Unit string }

// RunningOutside отбирает работающие юниты каталогов набора want (каталог drop-in -> владелец), чей slice не slice группы владельца; группы из skip не опрашиваются. units - Client.Units менеджера пользователя.
func RunningOutside(ctx context.Context, units func(context.Context, []UnitPrefix) ([]UnitSlice, error), want map[string]appbind.Dir, skip map[string]bool) ([]Outside, error) {
	type owner struct{ group, app string }
	owners := map[UnitPrefix]owner{}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		w := want[name]
		if skip[w.Group] {
			continue
		}
		prefix, typ := appbind.UnitPrefix(name)
		owners[UnitPrefix{Prefix: prefix, Type: typ}] = owner{w.Group, w.App}
	}
	if len(owners) == 0 {
		return nil, nil
	}
	found, err := units(ctx, slices.Collect(maps.Keys(owners)))
	if err != nil {
		return nil, err
	}
	var out []Outside
	for _, u := range found {
		o := owners[u.Prefix]
		if u.Slice != o.group+".slice" {
			out = append(out, Outside{Group: o.group, App: o.app, Unit: u.Name})
		}
	}
	return out, nil
}
