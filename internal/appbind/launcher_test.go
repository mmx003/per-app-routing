package appbind

import "testing"

func TestLauncherID(t *testing.T) {
	const uuid = "0a1b2c3d-4e5f-6789-abcd-ef0123456789"
	cases := []struct {
		unit string
		id   string
		ok   bool
	}{
		{"app-com.google.Chrome-4321.scope", "com.google.Chrome", true},
		{"app-gnome-org.gnome.Calculator-77.scope", "org.gnome.Calculator", true},
		{"app-flatpak-org.mozilla.firefox-12.scope", "org.mozilla.firefox", true},
		{"app-my\\x2dapp-9.scope", "my-app", true},
		{"app-test.x-555.scope", "test.x", true},
		{"app-org.kde.kate@0123abcd.service", "org.kde.kate", true},
		{"app-my\\x2dapp@autostart.service", "my-app", true},
		{"snap.discord.discord-" + uuid + ".scope", "discord_discord", true},
		{"snap.telegram-desktop.telegram-desktop-" + uuid + ".scope", "telegram-desktop_telegram-desktop", true},
		// не схемы запускателей
		{"run-r0123456789abcdef.scope", "", false},
		{"dbus.service", "", false},
		{"app-foo.scope", "", false},
		{"app--1.scope", "", false},
		{"app-foo-.scope", "", false},
		{"app-foo@.service", "foo", true},
		{"app-@x.service", "", false},
		{"app-gnome-foo@x.service", "", false},
		{"app-flatpak-foo@x.service", "", false},
		{"snap.discord.discord-1.scope", "", false},
		{"app-foo-1.slice", "", false},
		// дефис в имени без \x2d: запускатель и id слиты
		{"app-newl-foo-1.scope", "", false},
		// id, который apps не примет
		{"app-gnome-gnome-1.scope", "", false},
		{"app-flatpak-flatpak-1.scope", "", false},
		{"app-foo.desktop-1.scope", "", false},
	}
	for _, c := range cases {
		id, ok := LauncherID(c.unit)
		if id != c.id || ok != c.ok {
			t.Errorf("%s: (%q, %v), want (%q, %v)", c.unit, id, ok, c.id, c.ok)
		}
		if ok && ValidID(id) != nil {
			t.Errorf("%s: id %q не проходит ValidID", c.unit, id)
		}
	}
}
