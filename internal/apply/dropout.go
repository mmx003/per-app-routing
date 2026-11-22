package apply

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/config"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/state"
)

// Потолки сообщений о выпавших (цель dropout-search): строки журнала за проход и уведомления за проход - каждый вместе с «и ещё N».
const (
	maxDropLines = 20
	maxNotify    = 3
	busctlPath   = "/usr/bin/busctl"
	noPrefixNote = "префикс не выводится, сообщите о схеме"
)

// NotifyBlockLimit - срок всего блока уведомлений прохода на всех пользователей: блок идёт до блокировки состояния под общим сроком restore, и вместе с LockWaitLimit ему нужен запас на сверку сети (cmd/pa: restoreTimeout).
const NotifyBlockLimit = 20 * time.Second

// notifyLimit - срок уведомлений одного пользователя: молчащий менеджер одного не отнимает у следующего больше этого срока; notifyBlockLimit - потолок на всех вместе; переменные - ради теста.
var (
	notifyLimit      = 10 * time.Second
	notifyBlockLimit = NotifyBlockLimit
)

// dropFinding - выпавший юнит с пользователем его группы.
type dropFinding struct {
	user string
	uid  uint32
	dropout.Dropout
}

func (f dropFinding) key() string { return dropout.Key(f.uid, f.Unit) }

// hint - строка для конфига группы или пометка, что префикс вывести нельзя.
func (f dropFinding) hint() string {
	if f.Prefix == "" {
		return noPrefixNote
	}
	return fmt.Sprintf("prefixes: ['%s']", f.Prefix)
}

func (f dropFinding) line() string {
	return fmt.Sprintf("пользователь %s: приложение %s группы %s запущено вне группы: юнит %s; в конфиг группы: %s", f.user, appbind.Unescape(f.ID), f.Group, f.Unit, f.hint())
}

// dropSearch - итог поиска выпавших у пользователей групп.
type dropSearch struct {
	found    []dropFinding
	cuts     []string // обход оборван пределом
	failures []string // сбой чтения: код 1
	users    []uint32
	complete map[uint32]bool // дерево пользователя обойдено целиком: юнита, которого в нём нет, больше нет
}

// searchDropouts ищет выпавших у каждого пользователя групп: читает cgroup и drop-in в доме, менеджеров не трогает. Пользователь не вошёл - норма, строки нет.
func (d Deps) searchDropouts(groups []config.Group) dropSearch {
	s := dropSearch{complete: map[uint32]bool{}}
	if d.Cgroup == nil {
		return s
	}
	byUID := map[uint32][]config.Group{}
	for _, g := range groups {
		byUID[g.UID] = append(byUID[g.UID], g)
	}
	for _, uid := range slices.Sorted(maps.Keys(byUID)) {
		list := byUID[uid]
		names := make([]string, len(list))
		for i, g := range list {
			names[i] = g.Name
		}
		slices.Sort(names)
		user, home := list[0].User, list[0].Home
		s.users = append(s.users, uid)
		tree := dropout.Walk(d.Cgroup, uid, names)
		if tree.Err != nil {
			s.failures = append(s.failures, fmt.Sprintf("пользователь %s: чтение cgroup: %v (сбоев %d)", user, tree.Err, tree.ErrCount))
		}
		if tree.Cut != "" {
			s.cuts = append(s.cuts, fmt.Sprintf("пользователь %s: обход cgroup оборван (%s): названо найденное до обрыва", user, tree.Cut))
		}
		ok := tree.Complete()
		if tree.LoggedIn {
			dropIns, err := d.DropIns.List(home, uid)
			if err != nil {
				s.failures = append(s.failures, fmt.Sprintf("пользователь %s: drop-in приложений: %v", user, err))
				ok = false
			} else {
				for _, f := range dropout.Find(dropout.NewSet(dropIns, names), tree.Units, names) {
					s.found = append(s.found, dropFinding{user: user, uid: uid, Dropout: f})
				}
			}
		}
		s.complete[uid] = ok
	}
	return s
}

// dropLines - строки о выпавших, не больше limit вместе со строкой «и ещё N»; shown - названные поимённо.
func dropLines(items []dropFinding, limit int) (lines []string, shown []dropFinding) {
	shown = items
	if len(items) > limit {
		shown = items[:limit-1]
	}
	for _, f := range shown {
		lines = append(lines, f.line())
	}
	if rest := len(items) - len(shown); rest > 0 {
		lines = append(lines, fmt.Sprintf("и ещё %d выпавших юнитов", rest))
	}
	return lines, shown
}

// restoreDropouts - первый шаг сверки без --uid: до блокировки состояния, снимка, NetworkManager и сверки сети. Ищет выпавших у пользователей групп снимка applied, называет в журнале тех, о ком ещё не говорил, помнит названных и шлёт им уведомление. Код 1 - только сбой чтения и записи памяти; сами выпавшие код не меняют.
func (d Deps) restoreDropouts(ctx context.Context, p Paths) int {
	if d.Euid != 0 {
		return CodeOK
	}
	st, err := state.Load(p.StateDir)
	if err != nil || st.Applied == nil {
		return CodeOK
	}
	s := d.searchDropouts(configOf(st.Applied))
	code := CodeOK
	for _, m := range s.failures {
		d.warn("%s", m)
		code = CodePartial
	}
	for _, m := range s.cuts {
		d.warn("%s", m)
	}
	path := filepath.Join(p.RunDir, dropout.MemoryFile)
	mem := dropout.LoadMemory(path)
	var fresh []dropFinding
	for _, f := range s.found {
		if !mem[f.key()] {
			fresh = append(fresh, f)
		}
	}
	lines, shown := dropLines(fresh, maxDropLines)
	for _, l := range lines {
		d.warn("%s", l)
	}
	if err := d.remember(path, mem, s, shown); err != nil {
		d.warn("память сообщённого %s: %v", path, err)
		code = CodePartial
	}
	d.notifyDropouts(ctx, shown)
	return code
}

// remember записывает память: названные и ещё найденные, у пользователей с необойдённым целиком деревом - и прежние записи; файл пишется, только если память изменилась.
func (d Deps) remember(path string, mem dropout.Memory, s dropSearch, shown []dropFinding) error {
	next := dropout.Memory{}
	for _, uid := range s.users {
		if !s.complete[uid] {
			for _, k := range mem.OfUser(uid) {
				next[k] = true
			}
		}
	}
	named := map[string]bool{}
	for _, f := range shown {
		named[f.key()] = true
	}
	for _, f := range s.found {
		if mem[f.key()] || named[f.key()] {
			next[f.key()] = true
		}
	}
	if maps.Equal(mem, next) {
		return nil
	}
	return dropout.SaveMemory(path, next)
}

// notification - заголовок и текст одного уведомления рабочего стола и его адресат.
type notification struct {
	uid         uint32
	user        string
	title, body string
}

// notificationsFor - уведомления прохода: не больше maxNotify на весь проход вместе с уведомлением «и ещё N»; «и ещё N» получает владелец первого непоказанного выпавшего. items идут по возрастанию uid, порядок сохраняется.
func notificationsFor(items []dropFinding) []notification {
	one := items
	if len(items) > maxNotify {
		one = items[:maxNotify-1]
	}
	var out []notification
	for _, f := range one {
		out = append(out, notification{
			uid:   f.uid,
			user:  f.user,
			title: fmt.Sprintf("per-app-routing: %s вне группы %s", appbind.Unescape(f.ID), f.Group),
			body:  fmt.Sprintf("%s: %s", f.Unit, f.hint()),
		})
	}
	if rest := len(items) - len(one); rest > 0 {
		out = append(out, notification{
			uid:   items[len(one)].uid,
			user:  items[len(one)].user,
			title: fmt.Sprintf("per-app-routing: и ещё %d", rest),
			body:  "остальные выпавшие юниты названы в журнале: journalctl -u per-app-routing-restore",
		})
	}
	return out
}

// notifyArgv - команда транзиентной службы: вызов Notify службы уведомлений рабочего стола шиной сеанса пользователя (busctl входит в systemd); "--" обязателен, иначе busctl принимает срок "-1" за опцию. Сигнатура susssasa{sv}i: приложение, replaces_id, значок, заголовок, текст, действия (0), подсказки (0), срок (-1 - по умолчанию).
func notifyArgv(n notification) []string {
	return []string{busctlPath, "--user", "--", "call", "org.freedesktop.Notifications", "/org/freedesktop/Notifications", "org.freedesktop.Notifications", "Notify",
		"susssasa{sv}i", "per-app-routing", "0", "", n.title, n.body, "0", "0", "-1"}
}

// notifyDropouts шлёт названным выпавшим уведомления закрытым сокетом менеджера пользователя, не больше maxNotify за проход; срок notifyLimit у каждого пользователя свой, но весь блок не дольше notifyBlockLimit - остальное отведено ожиданию блокировки и сверке сети под общим сроком restore; сбой - строка журнала с причиной, юнит остаётся названным.
func (d Deps) notifyDropouts(ctx context.Context, shown []dropFinding) {
	list := notificationsFor(shown)
	if len(list) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, notifyBlockLimit)
	defer cancel()
	for start := 0; start < len(list); {
		end := start
		for end < len(list) && list[end].uid == list[start].uid {
			end++
		}
		d.notifyUser(ctx, list[start:end], start)
		start = end
	}
}

// notifyUser - уведомления одного пользователя в пределах notifyLimit; first - номер первого в проходе, чтобы имена служб не повторялись.
func (d Deps) notifyUser(ctx context.Context, list []notification, first int) {
	user, uid := list[0].user, list[0].uid
	if ctx.Err() != nil {
		d.warn("уведомление пользователю %s не отправлено: срок блока уведомлений %s исчерпан", user, notifyBlockLimit)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, notifyLimit)
	defer cancel()
	m, err := d.Managers.Dial(ctx, uid)
	if err != nil {
		d.warn("уведомление пользователю %s не отправлено: менеджер пользователя: %v", user, err)
		return
	}
	defer m.Close()
	for i, n := range list {
		name := fmt.Sprintf("per-app-routing-notify-%d-%d-%d.service", os.Getpid(), uid, first+i)
		if err := m.RunTransient(ctx, name, "per-app-routing: уведомление о приложении вне группы", notifyArgv(n)); err != nil {
			d.warn("уведомление пользователю %s не отправлено: %v", user, err)
		}
	}
}

// reportDropouts - apply после записи и снятия drop-in: те же выпавшие у вошедших пользователей групп конфига, включая защищённые, на каждом запуске, без уведомления и без памяти; код меняет только сбой чтения.
func (r *run) reportDropouts() {
	cfgs := make([]config.Group, len(r.all))
	for i, g := range r.all {
		cfgs[i] = g.cfg
	}
	s := r.d.searchDropouts(cfgs)
	for _, m := range s.failures {
		r.warnf("%s", m)
	}
	for _, m := range s.cuts {
		r.logf("%s", m)
	}
	lines, _ := dropLines(s.found, maxDropLines)
	for _, l := range lines {
		r.logf("%s", l)
	}
}
