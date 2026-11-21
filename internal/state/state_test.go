package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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
	mustWrite(t, filepath.Join(dir, "state.json"), `{"version":2,"groups":{}}`)
	if _, err := Load(dir); err == nil {
		t.Fatal("чужая версия принята")
	}
}

func TestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); err == nil {
		t.Fatal("второй запуск получил блокировку")
	}
	unlock()
	unlock2, err := Lock(dir)
	if err != nil {
		t.Fatalf("после снятия: %v", err)
	}
	unlock2()
}
