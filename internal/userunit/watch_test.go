package userunit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	godbus "github.com/godbus/dbus/v5"
)

func unitNew(name string) *godbus.Signal {
	return &godbus.Signal{Name: managerIface + ".UnitNew", Path: systemdPath, Body: []any{name, godbus.ObjectPath(unitPathBase + "x")}}
}

func propsChanged(path, iface string, changed map[string]godbus.Variant, invalidated []string) *godbus.Signal {
	return &godbus.Signal{Name: propsIface + ".PropertiesChanged", Path: godbus.ObjectPath(path), Body: []any{iface, changed, invalidated}}
}

func TestUnitEventOf(t *testing.T) {
	active := map[string]godbus.Variant{"ActiveState": godbus.MakeVariant("active"), "SubState": godbus.MakeVariant("running")}
	activating := map[string]godbus.Variant{"ActiveState": godbus.MakeVariant("activating")}
	other := map[string]godbus.Variant{"SubState": godbus.MakeVariant("running")}
	p := unitPathBase + "app_2dx_2d1_2escope"
	cases := []struct {
		name string
		sig  *godbus.Signal
		want UnitEvent
		ok   bool
	}{
		{"UnitNew", unitNew("app-x-1.scope"), UnitEvent{Name: "app-x-1.scope", New: true}, true},
		{"UnitNew без имени", unitNew(""), UnitEvent{}, false},
		{"переход в active", propsChanged(p, unitIface, active, nil), UnitEvent{Name: "app-x-1.scope"}, true},
		{"activating", propsChanged(p, unitIface, activating, nil), UnitEvent{}, false},
		{"другое свойство", propsChanged(p, unitIface, other, nil), UnitEvent{}, false},
		{"ActiveState без значения", propsChanged(p, unitIface, other, []string{"ActiveState"}), UnitEvent{Name: "app-x-1.scope"}, true},
		{"не интерфейс Unit", propsChanged(p, systemdDest+".Scope", active, nil), UnitEvent{}, false},
		{"путь не юнита", propsChanged(systemdPath, unitIface, active, nil), UnitEvent{}, false},
		{"чужой сигнал", &godbus.Signal{Name: managerIface + ".JobNew", Body: []any{uint32(1)}}, UnitEvent{}, false},
		{"короткое тело", &godbus.Signal{Name: propsIface + ".PropertiesChanged", Path: godbus.ObjectPath(p), Body: []any{unitIface}}, UnitEvent{}, false},
	}
	for _, c := range cases {
		got, ok := unitEventOf(c.sig)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s: (%+v, %v), want (%+v, %v)", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestIsAlreadySubscribed(t *testing.T) {
	if !isAlreadySubscribed(fmt.Errorf("обёрнуто: %w", godbus.Error{Name: systemdDest + ".AlreadySubscribed"})) {
		t.Fatal("ошибка AlreadySubscribed не узнана")
	}
	for _, err := range []error{nil, errors.New("x"), godbus.Error{Name: systemdDest + ".NoSuchUnit"}} {
		if isAlreadySubscribed(err) {
			t.Fatalf("%v принята за AlreadySubscribed", err)
		}
	}
}

func TestBusUnescape(t *testing.T) {
	for in, want := range map[string]string{
		"app_2dx_2d1_2escope":             "app-x-1.scope",
		"app_2dcom_2egoogle_2eChrome_2d1": "app-com.google.Chrome-1",
		"_":                               "",
		"plain":                           "plain",
		"a_5cx2db_40y":                    "a\\x2db@y",
		"bad_zz":                          "bad_zz",
		"tail_2":                          "tail_2",
	} {
		if got := busUnescape(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestListSlicesNamesOnlyOwnRegularSliceFiles(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if got, err := ListSlices(home, uid); err != nil || got != nil {
		t.Fatalf("без каталога: %v, %v", got, err)
	}
	for _, g := range []string{"vpn", "work"} {
		if _, err := WriteSlice(home, uid, gid, g); err != nil {
			t.Fatal(err)
		}
	}
	base := filepath.Join(home, ".config/systemd/user")
	if err := os.WriteFile(filepath.Join(base, "mine.slice"), []byte("[Unit]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "vpn.slice"), filepath.Join(base, "link.slice")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "note.txt"), []byte("# per-app-routing: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "dir.slice"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ListSlices(home, uid)
	if err != nil || !slices.Equal(got, []string{"vpn", "work"}) {
		t.Fatalf("%v, %v: ждали только vpn и work (чужой файл, симлинк, каталог и не .slice пропущены)", got, err)
	}
}

func TestListSlicesRefusesForeignHome(t *testing.T) {
	uid, _ := ids()
	if _, err := ListSlices(t.TempDir(), uid+1); err == nil {
		t.Fatal("дом чужого uid принят")
	}
}
