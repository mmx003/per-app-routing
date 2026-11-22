// Package config читает и проверяет /etc/per-app-routing/config.yaml: группы, их пользователей и выходы.
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"regexp"
	"sort"
	"strconv"
	"syscall"

	"go.yaml.in/yaml/v3"

	"per-app-routing/internal/appbind"
)

// DefaultPath - путь файла конфига.
const DefaultPath = "/etc/per-app-routing/config.yaml"

// MaxSize - наибольший размер файла конфига.
const MaxSize = 1 << 20

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	reserved = map[string]bool{"app": true, "background": true, "session": true, "user": true, "system": true, "machine": true, "init": true}
	lineRe   = regexp.MustCompile(`line (\d+)`)
)

// Group - группа из конфига вместе с данными её пользователя из /etc/passwd.
type Group struct {
	Name   string
	User   string
	Exit   string // имя соединения NetworkManager
	LAN    bool   // подсети, подключённые напрямую, входят в таблицу группы
	Strict bool   // при промахе по таблице группы пакет отклоняется, а не уходит основной таблицей
	UID    uint32
	GID    uint32
	Home   string
	Apps   []string // id приложений (имя ярлыка без .desktop), привязанных к группе; нет привязок - nil
	// Prefixes - имена каталогов drop-in без .d, которые уводят в группу юниты новой схемы имён запускателя; нет - nil
	Prefixes []string
	Line     int // строка ключа группы в файле
}

// Config - проверенный конфиг; группы отсортированы по имени.
type Config struct {
	Groups []Group
}

// User - данные пользователя группы.
type User struct {
	UID   uint32
	GID   uint32
	Home  string
	Login string // имя в /etc/passwd: у одного uid их может быть несколько, ищется по uid - первое
}

// Lookup находит пользователя по имени.
type Lookup func(name string) (User, error)

// LookupUID находит пользователя по uid: запись состояния помнит uid, а логин за ним могли переименовать или отдать другому.
type LookupUID func(uid uint32) (User, error)

// Options - швы Load: uid, которому должен принадлежать файл (root), и поиск пользователей.
type Options struct {
	OwnerUID uint32
	Lookup   Lookup
}

// Error - ошибка конфига с местом: путь:строка:столбец: сообщение.
type Error struct {
	Path string
	Line int
	Col  int
	Msg  string
	Err  error
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Error() string {
	switch {
	case e.Line == 0:
		return fmt.Sprintf("%s: %s", e.Path, e.Msg)
	case e.Col == 0:
		return fmt.Sprintf("%s:%d: %s", e.Path, e.Line, e.Msg)
	}
	return fmt.Sprintf("%s:%d:%d: %s", e.Path, e.Line, e.Col, e.Msg)
}

// ErrNoUser - пользователя нет в системе (в отличие от сбоя самого поиска).
var ErrNoUser = errors.New("пользователя нет в системе")

// SystemLookup ищет пользователя в системе: при CGO_ENABLED=0 os/user читает только /etc/passwd.
func SystemLookup(name string) (User, error) {
	return systemUser(user.Lookup(name))
}

// SystemLookupUID ищет пользователя по uid там же, где SystemLookup.
func SystemLookupUID(uid uint32) (User, error) {
	return systemUser(user.LookupId(strconv.FormatUint(uint64(uid), 10)))
}

// systemUser переводит ответ os/user в User; неизвестный пользователь - ErrNoUser, прочий сбой поиска - как есть.
func systemUser(u *user.User, err error) (User, error) {
	var unknown user.UnknownUserError
	var unknownID user.UnknownUserIdError
	if errors.As(err, &unknown) || errors.As(err, &unknownID) {
		return User{}, fmt.Errorf("%w: %w", ErrNoUser, err)
	}
	if err != nil {
		return User{}, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return User{}, fmt.Errorf("uid %q: %w", u.Uid, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return User{}, fmt.Errorf("gid %q: %w", u.Gid, err)
	}
	return User{UID: uint32(uid), GID: uint32(gid), Home: u.HomeDir, Login: u.Username}, nil
}

// ReadOptions - условия чтения файла конфига: владелец и запрет симлинка.
type ReadOptions struct {
	OwnerUID uint32
	NoFollow bool // симлинк на месте файла - отказ (так читает и пишет `apply --from-stdin`)
}

// notExistError - файла конфига нет; Is(fs.ErrNotExist) отличает его от сбоя чтения.
type notExistError struct{ path string }

func (e *notExistError) Error() string { return "нет конфига " + e.path }

func (e *notExistError) Is(target error) bool { return target == fs.ErrNotExist }

// ioError - отказ ввода-вывода на любом шаге чтения: причина доступна errors.Is.
func ioError(path string, err error) *Error { return &Error{Path: path, Msg: err.Error(), Err: err} }

// ReadFile читает файл конфига с проверкой по открытому дескриптору (обычный файл, владелец, права, размер); разбор - Parse.
func ReadFile(path string, o ReadOptions) ([]byte, error) {
	flags := os.O_RDONLY
	if o.NoFollow {
		flags |= syscall.O_NOFOLLOW | syscall.O_NONBLOCK // NONBLOCK: FIFO на месте файла не повесит open
	}
	f, err := os.OpenFile(path, flags, 0) // #nosec G304 -- путь конфига задаёт вызывающий
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, &notExistError{path: path}
		case o.NoFollow && errors.Is(err, syscall.ELOOP):
			return nil, &Error{Path: path, Msg: "симлинк: конфиг не перезаписывается"}
		}
		return nil, ioError(path, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, ioError(path, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.Mode().IsRegular():
		return nil, &Error{Path: path, Msg: "не обычный файл"}
	case !ok:
		return nil, &Error{Path: path, Msg: "нет данных о владельце файла"}
	case st.Uid != o.OwnerUID:
		return nil, &Error{Path: path, Msg: fmt.Sprintf("владелец файла uid %d, нужен uid %d", st.Uid, o.OwnerUID)}
	case fi.Mode().Perm()&0o022 != 0:
		return nil, &Error{Path: path, Msg: fmt.Sprintf("права %04o: запись для группы и остальных запрещена", fi.Mode().Perm())}
	case fi.Size() > MaxSize:
		return nil, &Error{Path: path, Msg: fmt.Sprintf("размер больше %d байт", MaxSize)}
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil {
		return nil, ioError(path, err)
	}
	if len(data) > MaxSize {
		return nil, &Error{Path: path, Msg: fmt.Sprintf("размер больше %d байт", MaxSize)}
	}
	return data, nil
}

// Load читает файл (ReadFile) и разбирает его целиком.
func Load(path string, o Options) (Config, []error) {
	data, err := ReadFile(path, ReadOptions{OwnerUID: o.OwnerUID})
	if err != nil {
		return Config{}, []error{err}
	}
	lookup := o.Lookup
	if lookup == nil {
		lookup = SystemLookup
	}
	return Parse(path, data, lookup)
}

// Parse разбирает и проверяет содержимое конфига, собирая все ошибки, а не первую.
func Parse(path string, data []byte, lookup Lookup) (Config, []error) {
	p := &parser{path: path, lookup: lookup}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		e := &Error{Path: path, Msg: err.Error()}
		if m := lineRe.FindStringSubmatch(err.Error()); m != nil {
			e.Line, _ = strconv.Atoi(m[1])
		}
		return Config{}, []error{e}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return Config{}, []error{&Error{Path: path, Msg: "пустой конфиг: нужен ключ groups"}}
	}
	p.top(doc.Content[0])
	if len(p.errs) > 0 {
		return Config{}, p.errs
	}
	sort.Slice(p.groups, func(i, j int) bool { return p.groups[i].Name < p.groups[j].Name })
	return Config{Groups: p.groups}, nil
}

type kv struct{ key, val *yaml.Node }

type parser struct {
	path   string
	lookup Lookup
	errs   []error
	groups []Group
	refs   []appRef // привязки всех групп в порядке файла: для проверки одного id в двух группах пользователя
	prefs  []appRef // префиксы всех групп в порядке файла: для проверки одного префикса в двух группах пользователя
}

// appRef - id из apps группы с местом в файле и пользователем группы (uid, а при неудачном поиске - логин).
type appRef struct {
	group, user, id string
	line, col       int
}

func (p *parser) errf(n *yaml.Node, format string, args ...any) {
	p.errs = append(p.errs, &Error{Path: p.path, Line: n.Line, Col: n.Column, Msg: fmt.Sprintf(format, args...)})
}

// entries - пары отображения; повтор ключа (yaml.v3 его не ловит), алиасы и составные ключи - ошибки.
func (p *parser) entries(n *yaml.Node, what, dup string) []kv {
	if n.Kind == yaml.AliasNode {
		p.errf(n, "алиасы YAML не поддерживаются")
		return nil
	}
	if n.Kind != yaml.MappingNode {
		p.errf(n, "%s: ожидается отображение ключ: значение", what)
		return nil
	}
	var out []kv
	seen := map[string]int{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			p.errf(k, "%s: ключ должен быть строкой", what)
			continue
		}
		if first, ok := seen[k.Value]; ok {
			p.errf(k, "повтор %s %q (первый раз в строке %d)", dup, k.Value, first)
			continue
		}
		seen[k.Value] = k.Line
		out = append(out, kv{k, v})
	}
	return out
}

func (p *parser) top(root *yaml.Node) {
	var groups *yaml.Node
	for _, e := range p.entries(root, "конфиг", "поле") {
		if e.key.Value != "groups" {
			p.errf(e.key, "неизвестное поле %s", e.key.Value)
			continue
		}
		groups = e.val
	}
	if groups == nil {
		p.errf(root, "нет ключа groups")
		return
	}
	if groups.Kind == yaml.ScalarNode && groups.Tag == "!!null" {
		return
	}
	for _, e := range p.entries(groups, "groups", "группа") {
		p.group(e.key, e.val)
	}
	p.shared(p.refs, "приложение %q уже привязано к группе %s того же пользователя (строка %d)")
	p.shared(p.prefs, "префикс %q уже указан у группы %s того же пользователя (строка %d)")
}

// CheckGroupName проверяет имя группы: единственное правило имени и для конфига, и для pa run.
func CheckGroupName(name string) error {
	switch {
	case !nameRe.MatchString(name):
		return fmt.Errorf("имя группы %q: нужны строчные латинские буквы, цифры и _, не больше 32 (дефис делает slice вложенным)", name)
	case reserved[name]:
		return fmt.Errorf("имя группы %q зарезервировано systemd", name)
	}
	return nil
}

func (p *parser) group(key, val *yaml.Node) {
	g := Group{Name: key.Value, LAN: true, Strict: true, Line: key.Line}
	if err := CheckGroupName(g.Name); err != nil {
		p.errf(key, "%s", err)
	}
	var haveUser, haveExit bool
	var userNode *yaml.Node
	var apps, prefixes []appPos
	for _, e := range p.entries(val, "группа "+g.Name, "поле") {
		switch e.key.Value {
		case "user":
			haveUser, userNode = true, e.val
			g.User = p.text(e.key, e.val)
		case "exit":
			haveExit = true
			g.Exit = p.text(e.key, e.val)
		case "lan":
			g.LAN = p.boolean(e.key, e.val, g.LAN)
		case "strict":
			g.Strict = p.boolean(e.key, e.val, g.Strict)
		case "apps":
			g.Apps, apps = p.apps(e.val)
		case "prefixes":
			g.Prefixes, prefixes = p.prefixes(e.val)
		default:
			p.errf(e.key, "неизвестное поле %s", e.key.Value)
		}
	}
	if val.Kind == yaml.MappingNode && !haveUser {
		p.errf(key, "у группы %s нет поля user", g.Name)
	}
	if val.Kind == yaml.MappingNode && !haveExit {
		p.errf(key, "у группы %s нет поля exit", g.Name)
	}
	if g.User != "" {
		u, err := p.lookup(g.User)
		if err != nil {
			p.errf(userNode, "пользователь %q не найден: %v", g.User, err)
		}
		g.UID, g.GID, g.Home = u.UID, u.GID, u.Home
		owner := "логин " + g.User
		if err == nil {
			owner = "uid " + strconv.FormatUint(uint64(u.UID), 10)
		}
		for _, a := range apps {
			p.refs = append(p.refs, appRef{group: g.Name, user: owner, id: a.id, line: a.line, col: a.col})
		}
		for _, a := range prefixes {
			p.prefs = append(p.prefs, appRef{group: g.Name, user: owner, id: a.id, line: a.line, col: a.col})
		}
	}
	p.groups = append(p.groups, g)
}

// appPos - id приложения и место его элемента в файле.
type appPos struct {
	id        string
	line, col int
}

// apps - список id приложений: только строки, каждый id проверяет appbind.ValidID, повтор в группе - ошибка.
func (p *parser) apps(val *yaml.Node) ([]string, []appPos) {
	return p.stringList(val, "apps", "приложения", appbind.ValidID)
}

// prefixes - список префиксов: только строки, каждый проверяет appbind.ValidPrefix, повтор в группе - ошибка.
func (p *parser) prefixes(val *yaml.Node) ([]string, []appPos) {
	return p.stringList(val, "prefixes", "префикса", appbind.ValidPrefix)
}

// stringList - общий разбор списка строк поля группы: алиасы YAML и не список - ошибка, элемент не строка (тег !!str) - ошибка, valid отклоняет неверное значение, повтор в группе - ошибка с номером строки первого (repeated - что повторено, в родительном падеже). Ошибочные элементы в результат не попадают.
func (p *parser) stringList(val *yaml.Node, field, repeated string, valid func(string) error) ([]string, []appPos) {
	switch {
	case val.Kind == yaml.AliasNode:
		p.errf(val, "алиасы YAML не поддерживаются")
		return nil, nil
	case val.Kind != yaml.SequenceNode:
		p.errf(val, "поле %s: ожидается список строк", field)
		return nil, nil
	}
	var list []string
	var pos []appPos
	first := map[string]int{}
	for _, item := range val.Content {
		switch {
		case item.Kind == yaml.AliasNode:
			p.errf(item, "алиасы YAML не поддерживаются")
			continue
		case item.Kind != yaml.ScalarNode || item.Tag != "!!str":
			p.errf(item, "поле %s: элемент должен быть строкой", field)
			continue
		}
		if err := valid(item.Value); err != nil {
			p.errf(item, "поле %s: %v", field, err)
			continue
		}
		if line, ok := first[item.Value]; ok {
			p.errf(item, "повтор %s %q (первый раз в строке %d)", repeated, item.Value, line)
			continue
		}
		first[item.Value] = item.Line
		list = append(list, item.Value)
		pos = append(pos, appPos{item.Value, item.Line, item.Column})
	}
	return list, pos
}

// shared: один id (приложение или префикс) у двух групп одного пользователя - ошибка на элементе второй группы; у разных пользователей допустимо.
func (p *parser) shared(refs []appRef, format string) {
	type key struct{ user, id string }
	seen := map[key]appRef{}
	for _, r := range refs {
		k := key{r.user, r.id}
		if f, ok := seen[k]; ok {
			p.errs = append(p.errs, &Error{Path: p.path, Line: r.line, Col: r.col,
				Msg: fmt.Sprintf(format, r.id, f.group, f.line)})
			continue
		}
		seen[k] = r
	}
}

// text - непустая строка; пустое значение - ошибка.
func (p *parser) text(key, val *yaml.Node) string {
	if val.Kind != yaml.ScalarNode {
		p.errf(val, "поле %s: ожидается строка", key.Value)
		return ""
	}
	if val.Tag == "!!null" || val.Value == "" {
		p.errf(val, "пустое поле %s", key.Value)
		return ""
	}
	return val.Value
}

// boolean - только true или false: yes, 1 и подобное - ошибка.
func (p *parser) boolean(key, val *yaml.Node, def bool) bool {
	if val.Kind == yaml.ScalarNode && val.Tag == "!!bool" {
		switch val.Value {
		case "true":
			return true
		case "false":
			return false
		}
	}
	p.errf(val, "поле %s: нужно true или false", key.Value)
	return def
}
