package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func u32(v uint32) *uint32 { return &v }

func TestAllocateSkipsForeignNumbers(t *testing.T) {
	occ := NewOccupied()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "etc/iproute2/rt_tables"), "255 local\n#c\n1000 mine # x\n0x3e9 hex\nbad line\nxx yy\n")
	mustWrite(t, filepath.Join(root, "usr/share/iproute2/rt_tables.d/a.conf"), "1002 other\n")
	if err := occ.AddRtTables(root); err != nil {
		t.Fatal(err)
	}
	occ.AddRule(1003, 1001, 0, nil)           // чужое правило: таблица 1003, приоритет 1001
	occ.AddRule(77, 500, 0x1000, u32(0xf000)) // метка под маской 0x1000/0xf000: занят весь 0x1000-0x1fff, пока не кончится
	table, mark, prio, err := Allocate(occ, New())
	if err == nil {
		t.Fatalf("метки 0x1000-0x1FFF все под маской, want ошибка, got table=%d mark=%#x prio=%d", table, mark, prio)
	}
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("err = %v, want ErrExhausted", err)
	}
	occ2 := NewOccupied()
	if err := occ2.AddRtTables(root); err != nil {
		t.Fatal(err)
	}
	occ2.AddRule(1003, 1001, 0x1000, nil) // метка 0x1000 занята точно
	table, mark, prio, err = Allocate(occ2, New())
	if err != nil {
		t.Fatal(err)
	}
	if table != 1004 || mark != 0x1001 || prio != 1002 {
		t.Fatalf("table=%d mark=%#x prio=%d, want 1004 (1000-1003 заняты) 0x1001 1002 (1000/1001 заняты чужим 1001)", table, mark, prio)
	}
}

func TestAllocateAvoidsOtherGroupsAndNeedsPairOfPriorities(t *testing.T) {
	st := New()
	st.Groups["a"] = Group{Table: 1000, Mark: 0x1000, Priority: 1000}
	occ := NewOccupied()
	occ.AddRule(5, 1003, 0, nil)
	table, mark, prio, err := Allocate(occ, st)
	if err != nil {
		t.Fatal(err)
	}
	if table != 1001 || mark != 0x1001 || prio != 1004 {
		t.Fatalf("table=%d mark=%#x prio=%d, want 1001 0x1001 1004 (1002 и 1003 нельзя: P+1=1003 занят)", table, mark, prio)
	}
}

func TestAllocateReservedTables(t *testing.T) {
	occ := NewOccupied()
	for _, n := range []int{0, 253, 254, 255} {
		if !occ.Tables[n] {
			t.Errorf("таблица %d должна быть занята", n)
		}
	}
}

func TestAllocateExhaustedPriorities(t *testing.T) {
	occ := NewOccupied()
	for p := PriorityMin; p <= PriorityMax; p++ {
		occ.Prios[p] = true
	}
	if _, _, _, err := Allocate(occ, New()); !errors.Is(err, ErrExhausted) {
		t.Fatalf("err = %v, want ErrExhausted", err)
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- каталог во временном корне теста
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil { // #nosec G306 -- файл во временном корне теста
		t.Fatal(err)
	}
}

func TestSaveLoadRoundTripAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "var")
	if s, err := Load(dir); err != nil || len(s.Groups) != 0 {
		t.Fatalf("Load без файла = %v, %v, want пустое", s, err)
	}
	s := New()
	s.Groups["vpn"] = Group{User: "a", UID: 1000, Table: 1000, Mark: 0x1000, Priority: 1000, Former: []Owner{{User: "b", UID: 1001}}}
	if err := Save(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || !got.Equal(s) {
		t.Fatalf("Load = %v, %v, want %v", got, err, s)
	}
	fi, err := os.Stat(filepath.Join(dir, "state.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("права файла = %v %v, want 0600", fi, err)
	}
	di, _ := os.Stat(dir)
	if di.Mode().Perm() != 0o755 {
		t.Fatalf("права каталога = %v, want 0755", di.Mode().Perm())
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("в каталоге %v, want только state.json", ents)
	}
}

func TestEqualSeesFormerOwners(t *testing.T) {
	a, b := New(), New()
	a.Groups["vpn"] = Group{User: "a", UID: 1000, Table: 1000}
	b.Groups["vpn"] = Group{User: "a", UID: 1000, Table: 1000, Former: []Owner{{User: "x", UID: 1}}}
	if a.Equal(b) || b.Equal(a) {
		t.Fatal("прежний владелец не виден в сравнении состояний")
	}
	if !b.Equal(b.Clone()) {
		t.Fatal("копия не равна оригиналу")
	}
}

func TestLoadRejectsBrokenAndForeignVersion(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "state.json"), "{not json")
	if _, err := Load(dir); err == nil {
		t.Fatal("битый JSON принят")
	}
	mustWrite(t, filepath.Join(dir, "state.json"), `{"version":3,"groups":{}}`)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "неизвестная версия состояния 3") {
		t.Fatalf("чужая версия: %v, want ошибка с «неизвестная версия состояния 3»", err)
	}
}

func TestLoadReadsVersion1WithoutSnapshotAndVersion2WithIt(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "state.json"), `{"version":1,"groups":{"vpn":{"user":"a","uid":1000,"table":1000,"mark":4096,"priority":1000}}}`)
	s, err := Load(dir)
	if err != nil || s.Applied != nil || len(s.Groups) != 1 {
		t.Fatalf("v1: %+v, %v, want группа без снимка", s, err)
	}
	want := AppliedGroup{Name: "vpn", User: "a", UID: 1000, GID: 1000, Home: "/home/a", Exit: "Office", LAN: true, Strict: true}
	s.Applied = []AppliedGroup{want}
	if err := Save(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || len(got.Applied) != 1 || got.Applied[0] != want {
		t.Fatalf("v2: %+v, %v, want снимок %+v", got, err, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "state.json")); !strings.Contains(string(b), `"version": 2`) { // #nosec G304 -- временный каталог теста
		t.Fatalf("Save пишет не v2: %s", b)
	}
}

func TestEqualSeesSnapshot(t *testing.T) {
	a, b := New(), New()
	b.Applied = []AppliedGroup{{Name: "vpn", Strict: true}}
	if a.Equal(b) || b.Equal(a) {
		t.Fatal("снимок не виден в сравнении")
	}
	c := b.Clone()
	c.Applied[0].Strict = false
	if !b.Applied[0].Strict {
		t.Fatal("Clone делит снимок с оригиналом")
	}
	if b.Equal(c) {
		t.Fatal("разный Strict в снимке не виден")
	}
	empty := New()
	empty.Applied = []AppliedGroup{}
	if empty.Equal(a) {
		t.Fatal("пустой снимок (groups: {}) и отсутствие снимка (v1) должны различаться")
	}
}

func TestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); err == nil || err.Error() != "другой pa apply уже работает" {
		t.Fatalf("второй запуск: %v, want сообщение «другой pa apply уже работает»", err)
	}
	unlock()
	unlock2, err := Lock(dir)
	if err != nil {
		t.Fatalf("после снятия: %v", err)
	}
	unlock2()
}

func TestLockWaitTakesLockAfterOtherReleasesIt(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(250 * time.Millisecond)
		unlock()
	}()
	start := time.Now()
	unlock2, err := LockWait(context.Background(), dir, 5*time.Second)
	if err != nil {
		t.Fatalf("LockWait: %v", err)
	}
	defer unlock2()
	if d := time.Since(start); d < 200*time.Millisecond || d > 3*time.Second {
		t.Fatalf("ожидание %v: не дождался освобождения или ждал слишком долго", d)
	}
}

func TestLockWaitFailsAfterLimitAndOnCancel(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now()
	if _, err := LockWait(context.Background(), dir, 300*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Fatalf("по лимиту: %v, want ErrLocked", err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
		t.Fatalf("лимит 300 мс, ждал %v", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := LockWait(ctx, dir, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("при отмене: %v, want context.Canceled", err)
	}
}
