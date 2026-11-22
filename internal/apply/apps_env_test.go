package apply

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/config"
	"per-app-routing/internal/nm"
)

const kdeService = "KDE_APPLICATIONS_AS_SERVICE=1"

// Обход без прохода по юнитам (sweepRest) не знает gid пользователя: даже незащищённая группа с apps не должна дать запись файла режима службы, только удержание.
func TestEnvHeldOfNeverWrites(t *testing.T) {
	cases := []struct {
		name   string
		groups []*group
		want   envWant
	}{
		{"нет групп", nil, envRemove},
		{"группа без apps", []*group{{}}, envRemove},
		{"защищённая группа с apps", []*group{{failed: true, cfg: config.Group{Apps: []string{"a"}}}}, envKeep},
		{"удержанная группа с apps", []*group{{held: true, cfg: config.Group{Apps: []string{"a"}}}}, envKeep},
		{"незащищённая группа с apps", []*group{{cfg: config.Group{Apps: []string{"a"}}}}, envKeep},
		{"без apps и с apps", []*group{{}, {failed: true, cfg: config.Group{Apps: []string{"a"}}}}, envKeep},
	}
	for _, c := range cases {
		if got := envHeldOf(c.groups); got != c.want {
			t.Errorf("%s: %d, ждали %d", c.name, got, c.want)
		}
	}
}

func TestAppsKDEServiceFileWrittenWithMarkerOnceWithoutReload(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	f := e.f
	got := string(f.envFiles[1000])
	if !strings.HasPrefix(got, "# per-app-routing: ") || !strings.HasSuffix(got, "\n"+kdeService+"\n") || len(f.envFiles) != 1 {
		t.Fatalf("файл режима службы %q, файлов %d", got, len(f.envFiles))
	}
	if n := f.count("Reload 1000"); n != 2 { // один за drop-in до Enable, один внутри Enable; файл окружения третьего не просит
		t.Fatalf("перечитываний %d: %v", n, f.log)
	}
	mustCode(t, e, 0)
	if f.idx("WriteEnvFile") >= 0 || !strings.Contains(e.stdout.String(), "изменений нет") {
		t.Fatalf("повтор записал файл или не сказал «изменений нет»: %v; %q", f.log, e.stdout.String())
	}
}

func TestAppsKDEServiceFileAbsentWithoutApps(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.setConfig(boundCfg("[]"))
	mustCode(t, e, 0)
	if len(e.f.envFiles) != 0 || e.f.idx("WriteEnvFile") >= 0 {
		t.Fatalf("файл режима службы без привязок: %v", e.f.log)
	}
}

// Признак подсказки - сеанс начат до записи файла, а не окружение менеджера: daemon-reload первого же apply кладёт переменную в Environment, сеанс KDE при этом прежний.
func TestAppsKDEServiceRelogHintEveryRunUntilSessionRestartedCodeUnchanged(t *testing.T) {
	const hint = "выйдите из сеанса и войдите снова: KDE начнёт запускать приложения службами"
	e := newEnv(t, boundCfg("[discord]"))
	for i := range 3 {
		mustCode(t, e, 0)
		if !strings.Contains(e.stderr.String(), hint) {
			t.Fatalf("запуск %d: нет подсказки: %s", i, e.stderr.String())
		}
		if i == 0 && !slices.Contains(e.f.envs[1000], kdeService) {
			t.Fatalf("фальшивый менеджер не перечитал environment.d при Reload: %v", e.f.envs[1000])
		}
	}
	e.f.relogin(1000)
	mustCode(t, e, 0)
	if strings.Contains(e.stderr.String(), "выйдите из сеанса") {
		t.Fatalf("менеджер стартовал после записи файла, а подсказка напечатана: %s", e.stderr.String())
	}
	e.f.envFiles[1000] = []byte("# per-app-routing: правка\nFOO=bar\n")
	mustCode(t, e, 0)
	if !strings.Contains(e.stderr.String(), hint) {
		t.Fatalf("файл переписан после входа, а подсказки нет: %s", e.stderr.String())
	}
}

func TestAppsKDEServiceHintPrintedWhenStartOrFileTimeUnknown(t *testing.T) {
	for _, op := range []string{"StartTime", "ModTime"} {
		e := newEnv(t, boundCfg("[discord]"))
		mustCode(t, e, 0)
		e.f.relogin(1000)
		e.f.fail[op] = errors.New("нет")
		mustCode(t, e, 0)
		if !strings.Contains(e.stderr.String(), "выйдите из сеанса") {
			t.Fatalf("%s не прочитан, а подсказки нет: %s", op, e.stderr.String())
		}
	}
}

func TestAppsKDEServiceHintSilentWhenEnvironmentUnknownOrFileNotOurs(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.fail["Environment"] = errors.New("шина")
	mustCode(t, e, CodePartial)
	if strings.Contains(e.stderr.String(), "выйдите из сеанса") {
		t.Fatalf("окружение менеджера неизвестно, а подсказка напечатана: %s", e.stderr.String())
	}
	e = newEnv(t, boundCfg("[discord]"))
	e.f.envFiles[1000] = []byte("FOO=bar\n")
	mustCode(t, e, CodePartial)
	if strings.Contains(e.stderr.String(), "выйдите из сеанса") {
		t.Fatalf("файл чужой и не записан, а подсказка напечатана: %s", e.stderr.String())
	}
}

func TestAppsKDEServiceForeignFileKeptCode1OthersWritten(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.envFiles[1000] = []byte("FOO=bar\n")
	mustCode(t, e, CodePartial)
	if string(e.f.envFiles[1000]) != "FOO=bar\n" || !strings.Contains(e.stderr.String(), "environment.d/90-per-app-routing.conf: чужой файл, не тронут") {
		t.Fatalf("чужой файл изменён или нет сообщения: %q; %s", e.f.envFiles[1000], e.stderr.String())
	}
	if len(e.f.dropins) != 4 {
		t.Fatalf("drop-in не записаны из-за чужого файла окружения: %v", e.f.dropDirs(1000))
	}
}

func TestAppsKDEServiceForeignFileNeverRemoved(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.f.envFiles[1000] = []byte("FOO=bar\n")
	e.setConfig(oneGroup)
	mustCode(t, e, CodePartial)
	if string(e.f.envFiles[1000]) != "FOO=bar\n" || !strings.Contains(e.stderr.String(), "чужой файл, не тронут") {
		t.Fatalf("чужой файл снят: %q; %s", e.f.envFiles[1000], e.stderr.String())
	}
}

func TestAppsKDEServiceWriteFailureIsCode1AndBindingStays(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.fail["WriteEnvFile"] = errors.New("диск")
	mustCode(t, e, CodePartial)
	if len(e.f.dropins) != 4 || !strings.Contains(e.stderr.String(), "режим службы KDE") {
		t.Fatalf("drop-in %d, stderr %s", len(e.f.dropins), e.stderr.String())
	}
}

func TestAppsKDEServiceFileRemovedWhenLastAppsGoneInAllWays(t *testing.T) {
	cases := map[string]struct {
		cfg    string
		tweak  func(*fake)
		wantRm bool
	}{
		"apps убран":           {oneGroup, nil, true},
		"apps: []":             {boundCfg("[]"), nil, true},
		"groups: {}":           {"groups: {}\n", nil, true},
		"groups: {}, не вошёл": {"groups: {}\n", func(f *fake) { f.running[1000] = false }, true},
		"группа без apps остаётся": {oneGroup + "  other:\n    user: alice\n    exit: Home\n    apps: [x]\n", nil, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, boundCfg("[discord]"))
			mustCode(t, e, 0)
			if len(e.f.envFiles) != 1 {
				t.Fatalf("после привязки файла нет")
			}
			e.setConfig(c.cfg)
			if c.tweak != nil {
				c.tweak(e.f)
			}
			mustCode(t, e, 0)
			if gone := len(e.f.envFiles) == 0; gone != c.wantRm {
				t.Fatalf("файл снят=%v, want %v: %v", gone, c.wantRm, e.f.log)
			}
			if c.wantRm && !strings.Contains(e.stdout.String(), "снят файл режима службы KDE") {
				t.Fatalf("stdout %q", e.stdout.String())
			}
		})
	}
}

func TestAppsKDEServiceFileStaysWhileGroupWithAppsIsProtectedAndIsNotWrittenForIt(t *testing.T) {
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [x]\n  b:\n    user: alice\n    exit: Home\n"
	e := newEnv(t, cfg)
	mustCode(t, e, 0)
	e.setConfig("groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [x]\n")
	e.f.exitsErr = errors.New("нет шины")
	mustCode(t, e, CodePartial)
	if len(e.f.envFiles) != 1 || e.f.idx("RemoveEnvFile") >= 0 {
		t.Fatalf("файл удержанной группы тронут: %v", e.f.log)
	}
	e = newEnv(t, boundCfg("[discord]"))
	e.f.exitsErr = errors.New("нет шины")
	mustCode(t, e, CodePartial)
	if e.f.idx("WriteEnvFile") >= 0 || len(e.f.envFiles) != 0 {
		t.Fatalf("файл записан для удержанной группы: %v", e.f.log)
	}
	e = newEnv(t, boundCfg("[discord]"))
	e.f.exits["Office"] = nm.Exit{Err: errors.New("нет ответа")}
	e.f.running[1000] = false
	mustCode(t, e, CodePartial)
	if e.f.idx("WriteEnvFile") >= 0 {
		t.Fatalf("файл записан пользователю без менеджера: %v", e.f.log)
	}
}

func TestAppsKDEServiceFileStaysForSkippedUserWithApps(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.f.running[1000] = false
	mustCode(t, e, CodePartial)
	if len(e.f.envFiles) != 1 || e.f.idx("RemoveEnvFile") >= 0 {
		t.Fatalf("пользователь не вошёл, а файл тронут: %v", e.f.log)
	}
}

func TestAppsKDEServiceFileRemovalFailureIsCode1(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig("groups: {}\n")
	e.f.fail["RemoveEnvFile"] = errors.New("диск")
	mustCode(t, e, CodePartial)
	if len(e.f.envFiles) != 1 || !strings.Contains(e.stderr.String(), "режим службы KDE") {
		t.Fatalf("stderr %s", e.stderr.String())
	}
	delete(e.f.fail, "RemoveEnvFile")
	e.setConfig(oneGroup)
	e.f.running[1000] = true
	mustCode(t, e, 0)
	if len(e.f.envFiles) != 0 {
		t.Fatalf("повтор не снял: %v", e.f.log)
	}
}

func TestAppsKDEServiceFilePerUser(t *testing.T) {
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [x]\n  b:\n    user: bob\n    exit: Office\n"
	e := newEnv(t, cfg)
	mustCode(t, e, 0)
	if _, ok := e.f.envFiles[1000]; !ok || len(e.f.envFiles) != 1 {
		t.Fatalf("файлы %v", e.f.envFiles)
	}
}

func TestAppsRestoreNeverTouchesKDEServiceFile(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	delete(e.f.envFiles, 1000)
	if code := e.restore(nil); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	if e.f.idx("WriteEnvFile") >= 0 || len(e.f.envFiles) != 0 {
		t.Fatalf("restore записал файл: %v", e.f.log)
	}
	e.f.envFiles[1001] = appbind.EnvContent()
	if code := e.restore(nil); code != 0 || e.f.idx("RemoveEnvFile") >= 0 {
		t.Fatalf("restore снял файл: %v", e.f.log)
	}
}
