package draft

import (
	"strings"
	"testing"

	"per-app-routing/internal/desktop"
)

func joined(r Report) string {
	return strings.Join(r.Effects, "\n") + "\n" + strings.Join(r.Warnings, "\n")
}

func in(file, dr []Group, fa, da int) ChangeInput {
	idx := desktop.IndexOf([]desktop.Entry{{ID: "x", Key: "k"}, {ID: "x-nb", Key: "k"}}, nil)
	return ChangeInput{FileOwn: file, DraftOwn: dr, FileAll: fa, DraftAll: da, Idx: idx, Scanned: true, Home: "/home/alice", UID: 1000, Login: "alice"}
}

var gx = Group{Name: "vpn", User: "alice", Exit: "Office", LAN: true, Strict: true, Apps: []string{"x"}}

func TestChangesAddedGroupWithAppsListsEffectsDropInsKdeEnvAndHooks(t *testing.T) {
	r := Changes(in(nil, []Group{gx}, 0, 1))
	got := joined(r)
	for _, want := range []string{
		"группа vpn: юнит /home/alice/.config/systemd/user/vpn.slice", "ip rule группы", "prohibit", "правило метки nft (таблица per_app_routing)",
		"masquerade через Office (таблица per_app_routing_nat)",
		"drop-in /home/alice/.config/systemd/user/app-x-.scope.d/90-per-app-routing.conf записывается",
		"drop-in /home/alice/.config/systemd/user/app-x\\x2dnb-.scope.d/90-per-app-routing.conf записывается",
		"файл режима службы KDE /home/alice/.config/environment.d/90-per-app-routing.conf записывается",
		"/etc/systemd/system/user@1000.service.d/90-per-app-routing.conf записывается",
		"хуки восстановления записываются: /etc/systemd/system/per-app-routing-restore.service",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("нет %q в:\n%s", want, got)
		}
	}
	if len(r.Added) != 1 || r.Added[0] != "vpn" || r.Empty || r.Effects[len(r.Effects)-1] != SyncLine {
		t.Fatalf("%+v", r)
	}
}

func TestChangesRemovedLastGroupWithAppsDropsDropInsKdeEnvAndHooks(t *testing.T) {
	r := Changes(in([]Group{gx}, nil, 1, 0))
	got := joined(r)
	for _, want := range []string{"drop-in /home/alice/.config/systemd/user/app-x-.scope.d/90-per-app-routing.conf снимается", "файл режима службы KDE /home/alice/.config/environment.d/90-per-app-routing.conf снимается",
		"процессы останутся в slice", "хуки восстановления снимаются", "user@1000.service.d/90-per-app-routing.conf снимается"} {
		if !strings.Contains(got, want) {
			t.Errorf("нет %q в:\n%s", want, got)
		}
	}
	if len(r.Removed) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestChangesFieldDiffsAndEffectsForExitLanStrictAndAppsAsSets(t *testing.T) {
	d := gx.Clone()
	d.Exit, d.LAN, d.Strict, d.Apps = "Home", false, false, []string{"x", "y"}
	r := Changes(in([]Group{gx}, []Group{d}, 3, 3))
	if len(r.Changed) != 1 || len(r.Changed[0].Fields) != 4 {
		t.Fatalf("%+v", r.Changed)
	}
	want := map[string]FieldDiff{"exit": {"exit", "Office", "Home"}, "lan": {"lan", "да", "нет"}, "strict": {"strict", "без сети", "обычный маршрут"}, "apps": {"apps", "x", "x, y"}}
	for _, f := range r.Changed[0].Fields {
		if want[f.Field] != f {
			t.Errorf("%+v", f)
		}
	}
	got := joined(r)
	for _, w := range []string{"Office -> Home", "подсети локальной сети в таблице группы снимаются", "prohibit при падении выхода снимается"} {
		if !strings.Contains(got, w) {
			t.Errorf("нет %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "хуки") || strings.Contains(got, "KDE") {
		t.Errorf("хуки и режим KDE не меняются:\n%s", got)
	}
}

func TestChangesEqualGroupsAreEmptyButSyncLineStays(t *testing.T) {
	b := gx.Clone()
	b.Apps = []string{"x"}
	r := Changes(in([]Group{gx}, []Group{b}, 2, 2))
	if !r.Empty || len(r.Added)+len(r.Removed)+len(r.Changed) != 0 || len(r.Effects) != 1 || r.Effects[0] != SyncLine {
		t.Fatalf("%+v", r)
	}
}

func TestChangesWarnsAboutSharedExecutableAndUnscannedIndex(t *testing.T) {
	idx := desktop.IndexOf([]desktop.Entry{{ID: "x", Key: "k"}, {ID: "z", Key: "k"}}, nil)
	a, b := gx, Group{Name: "other", User: "alice", Exit: "E", Strict: true, Apps: []string{"z"}}
	r := Changes(ChangeInput{DraftOwn: []Group{a, b}, DraftAll: 2, Idx: idx, Scanned: false, Home: "/h", UID: 1})
	got := joined(r)
	if !strings.Contains(got, "делят исполняемый файл") || !strings.Contains(got, "соседи по исполняемому файлу не найдены") {
		t.Fatalf("%s", got)
	}
}
