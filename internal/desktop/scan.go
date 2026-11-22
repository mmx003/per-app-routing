package desktop

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/safefs"
)

// Границы скана: ярлык не больше 1 MiB (как config.yaml), на пользователя не больше 10000 ярлыков и 64 MiB прочитанного.
const (
	MaxFile   = 1 << 20
	MaxFiles  = 10000
	MaxBytes  = 64 << 20
	maxDepth  = 3
	homeFlags = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS
)

// errReported - каталог пропущен, причина уже записана в ошибки или заметки скана.
var errReported = errors.New("пропущен")

// systemOwner - владелец системных каталогов ярлыков; переменная ради теста, который не root.
var systemOwner uint32

// afterList - шов теста: вызывается после чтения каталога, до открытия его записей.
var afterList func(dir string)

// Entry - ярлык или файл автозапуска.
type Entry struct {
	ID              string // имя файла без .desktop; у подкаталога - путь с - вместо /
	Path            string
	Key             string // ключ тождества исполняемого файла (Key); пусто - соседей нет
	DBusActivatable bool
	Name            string // Name ярлыка без локали; пусто - ключа нет
	Type            string // Type из ярлыка (Application, Link, Directory)
	NoDisplay       bool   // ярлык скрыт из меню, но установлен
	Snap            bool   // ярлык из каталога snapd
	SnapName        string
	SnapApp         string
}

// Index - найденные ярлыки по id (первый каталог выигрывает), ярлыки автозапуска и классы приложений с одним исполняемым файлом.
type Index struct {
	Apps      map[string]Entry
	Autostart map[string]Entry
	Notes     []string // каталоги, пропущенные без ошибки
	byKey     map[string][]string
}

func newIndex() *Index {
	return &Index{Apps: map[string]Entry{}, Autostart: map[string]Entry{}, byKey: map[string][]string{}}
}

func (ix *Index) add(e Entry, auto bool) {
	if auto {
		ix.Autostart[e.ID] = e
	} else {
		ix.Apps[e.ID] = e
	}
	if e.Key == "" {
		return
	}
	for _, id := range ix.byKey[e.Key] {
		if id == e.ID {
			return
		}
	}
	ix.byKey[e.Key] = append(ix.byKey[e.Key], e.ID)
}

// IndexOf собирает индекс из готовых записей (для тестов и подстановок).
func IndexOf(apps, autostart []Entry) *Index {
	ix := newIndex()
	for _, e := range apps {
		ix.add(e, false)
	}
	for _, e := range autostart {
		ix.add(e, true)
	}
	return ix
}

// Neighbors - id других ярлыков и файлов автозапуска, запускающих тот же исполняемый файл, что и id; по порядку, без самого id.
func (ix *Index) Neighbors(id string) []string {
	set := map[string]bool{}
	for _, e := range []Entry{ix.Apps[id], ix.Autostart[id]} {
		if e.Key == "" {
			continue
		}
		for _, n := range ix.byKey[e.Key] {
			if n != id {
				set[n] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

type scanner struct {
	home    string
	uid     uint32
	res     Resolver
	homefd  int
	homeErr error
	opened  bool
	files   int
	bytes   int64
	stop    bool
	errs    []error
	ix      *Index
}

// Scan читает ярлыки и автозапуск из каталогов d. Дом пользователя читается от дома через openat2 (RESOLVE_BENEATH, без magic-ссылок): симлинки внутри дома работают, выход за дом - ярлык не найден. Системный каталог открывается по пути и читается, если принадлежит root и закрыт на запись группе и остальным; его подкаталоги (без следования по симлинкам, с той же проверкой) и файлы открываются от дескриптора проверенного каталога, поэтому подмена компонента пути после проверки не меняет, что читает root. Файл - только обычный, не больше MaxFile, открытие без блокировки; прочее - ярлык не найден. Hidden=true считается удалением: id маскируется. Ошибки - то, что помешало прочитать каталог или превысило границы.
func Scan(home string, uid uint32, d Dirs, r Resolver) (*Index, []error) {
	s := &scanner{home: filepath.Clean(home), uid: uid, res: r, homefd: -1, ix: newIndex()}
	defer func() {
		if s.homefd >= 0 {
			_ = unix.Close(s.homefd)
		}
	}()
	for _, set := range []struct {
		dirs []Dir
		auto bool
	}{{d.Apps, false}, {d.Autostart, true}} {
		seen := map[string]bool{}
		for _, dir := range set.dirs {
			s.walk(dir, "", -1, 0, seen, set.auto)
		}
	}
	return s.ix, s.errs
}

func (s *scanner) fail(format string, a ...any) {
	s.errs = append(s.errs, fmt.Errorf(format, a...))
}

func skippable(err error) bool {
	return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ELOOP)
}

func (s *scanner) rel(d Dir, sub string) string {
	return strings.TrimPrefix(filepath.Join(d.Path, sub), s.home+"/")
}

func (s *scanner) openHome() bool {
	if !s.opened {
		s.opened = true
		fd, err := safefs.OpenHome(s.home, s.uid)
		if err != nil {
			s.homeErr = err
			s.errs = append(s.errs, err)
		} else {
			s.homefd = fd
		}
	}
	return s.homefd >= 0
}

func (s *scanner) openDir(d Dir, sub string, parent int) (int, error) {
	if d.InHome {
		if !s.openHome() {
			return -1, errReported
		}
		return safefs.Openat2(s.homefd, s.rel(d, sub), unix.O_DIRECTORY|unix.O_RDONLY, 0, homeFlags)
	}
	p := filepath.Join(d.Path, sub)
	var fd int
	var err error
	if sub == "" {
		fd, err = unix.Open(p, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	} else {
		fd, err = unix.Openat(parent, path.Base(sub), unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	}
	if err != nil {
		return -1, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	if st.Uid != systemOwner || st.Mode&0o022 != 0 {
		_ = unix.Close(fd)
		s.ix.Notes = append(s.ix.Notes, fmt.Sprintf("каталог ярлыков %s не принадлежит root или открыт на запись, пропущен", p))
		return -1, errReported
	}
	return fd, nil
}

func (s *scanner) openFile(d Dir, sub, name string, dirfd int) (int, error) {
	const flags = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOCTTY
	if d.InHome {
		return safefs.Openat2(s.homefd, s.rel(d, path.Join(sub, name)), flags, 0, homeFlags)
	}
	return unix.Openat(dirfd, name, flags|unix.O_CLOEXEC, 0)
}

func (s *scanner) walk(d Dir, sub string, parent, depth int, seen map[string]bool, auto bool) {
	if s.stop {
		return
	}
	fd, err := s.openDir(d, sub, parent)
	if err != nil {
		if !skippable(err) && !errors.Is(err, errReported) {
			s.fail("каталог ярлыков %s: %w", filepath.Join(d.Path, sub), err)
		}
		return
	}
	f := os.NewFile(uintptr(fd), filepath.Join(d.Path, sub)) // #nosec G115 -- дескриптор из open
	defer func() { _ = f.Close() }()
	ents, err := f.ReadDir(-1)
	if err != nil {
		s.fail("каталог ярлыков %s: %w", filepath.Join(d.Path, sub), err)
	}
	if afterList != nil {
		afterList(filepath.Join(d.Path, sub))
	}
	dirfd := int(f.Fd()) // #nosec G115 -- дескриптор из open
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, e := range ents {
		if s.stop {
			return
		}
		name := e.Name()
		switch {
		case e.IsDir():
			if !auto && depth < maxDepth {
				s.walk(d, path.Join(sub, name), dirfd, depth+1, seen, auto)
			}
		case strings.HasSuffix(name, ".desktop"):
			s.file(d, sub, name, dirfd, seen, auto)
		}
	}
}

func (s *scanner) file(d Dir, sub, name string, dirfd int, seen map[string]bool, auto bool) {
	id := strings.ReplaceAll(strings.TrimSuffix(path.Join(sub, name), ".desktop"), "/", "-")
	if seen[id] {
		return
	}
	if s.files >= MaxFiles || s.bytes >= MaxBytes {
		s.fail("поиск ярлыков прерван: больше %d файлов или %d МиБ", MaxFiles, MaxBytes>>20)
		s.stop = true
		return
	}
	fd, err := s.openFile(d, sub, name, dirfd)
	if err != nil {
		return
	}
	s.files++
	data, err := safefs.ReadRegular(fd, name, MaxFile)
	if err != nil {
		return
	}
	s.bytes += int64(len(data))
	seen[id] = true
	fields := ParseEntry(data)
	if fields.Hidden {
		return
	}
	e := Entry{ID: id, Path: filepath.Join(d.Path, sub, name), Key: Key(fields, s.res), DBusActivatable: fields.DBusActivatable, Name: fields.Name, Type: fields.Type, NoDisplay: fields.NoDisplay}
	if d.Snap && !auto {
		base := strings.TrimSuffix(name, ".desktop")
		if i := strings.LastIndex(base, "_"); i > 0 {
			e.Snap, e.SnapApp, e.SnapName = true, base[i+1:], fields.SnapInstance
			if e.SnapName == "" {
				e.SnapName = strings.ReplaceAll(base[:i], "+", "_")
			}
		}
	}
	s.ix.add(e, auto)
}
