// Package apply приводит систему к группам из конфига: slice, правило метки nft, ip rule, таблица группы и masquerade.
package apply

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/google/nftables"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/config"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/hooks"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nftmasq"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/route"
	"per-app-routing/internal/state"
	"per-app-routing/internal/userunit"
	"per-app-routing/internal/wgdev"
)

// Таблицы nft утилиты: только эти два имени apply читает и меняет.
const (
	MarkTable = "per_app_routing"
	NATTable  = "per_app_routing_nat"
)

// Коды возврата Run.
const (
	CodeOK      = 0
	CodePartial = 1
	CodeConfig  = 3
	CodeNotRoot = 4
)

// Exits - выходы групп: состояние соединений NetworkManager по имени.
type Exits interface {
	Resolve(ctx context.Context, names []string) (map[string]nm.Exit, error)
}

// Net - netlink: ip rule, маршруты и устройства.
type Net interface {
	Rules(family int) ([]netlink.Rule, error)
	RuleAdd(r netlink.Rule) error
	RuleDel(r netlink.Rule) error
	Routes(family, table int) ([]netlink.Route, error)
	Tables(family int) (map[int]bool, error)
	RouteAdd(r netlink.Route) error
	RouteDel(r netlink.Route) error
	LinkIndex(name string) (int, error)
}

// NFT - nftables: правила меток и masquerade.
type NFT interface {
	CgroupID(path string) (uint64, error)
	Marks() (map[string]nftmark.LoadedRule, []nftmark.Underlay, error)
	SetMarks(groups []nftmark.Group, guards []nftmark.Guard, underlay []nftmark.Underlay) error
	Masq() ([]nftmasq.Entry, error)
	SyncMasq(want []nftmasq.Entry) (bool, error)
}

// Manager - менеджер systemd одного пользователя.
type Manager interface {
	Reload(ctx context.Context) error
	Status(ctx context.Context, unit string) (userunit.Status, error)
	// Enable включает юнит и перечитывает менеджер, как systemctl enable: вызывающие после него не перечитывают.
	Enable(ctx context.Context, unit string) error
	Disable(ctx context.Context, unit string) error
	Start(ctx context.Context, unit string) error
	Stop(ctx context.Context, unit string) error
	Enqueue(ctx context.Context, unit string) error
	// RunTransient запускает транзиентную службу Type=oneshot с командой argv (argv[0] - абсолютный путь), аргументы передаются как есть, и ждёт её завершения.
	RunTransient(ctx context.Context, name, description string, argv []string) error
	Environment(ctx context.Context) ([]string, error)
	// StartTime - когда менеджер стартовал: environment.d он читает при старте и при daemon-reload.
	StartTime(ctx context.Context) (time.Time, error)
	Units(ctx context.Context, prefixes []userunit.UnitPrefix) ([]userunit.UnitSlice, error)
	Close()
}

// SystemManager открывает менеджер systemd системы.
type SystemManager interface {
	Dial(ctx context.Context) (Manager, error)
}

// Flags - флаги «группа открыта», без которых slice группы не стартует.
type Flags interface {
	Open(uid uint32, group string) error
	Drop(uid uint32, group string) error
	Close(uid uint32) error
}

// UserManagers открывает менеджеры пользователей; пользователь не вошёл - userunit.ErrNotRunning.
type UserManagers interface {
	Dial(ctx context.Context, uid uint32) (Manager, error)
}

// UnitFiles - файлы юнитов slice в домашних каталогах.
type UnitFiles interface {
	Write(home string, uid, gid uint32, group string) (bool, error)
	Check(home string, uid uint32, group string) (bool, error)
	Remove(home string, uid uint32, group string) (bool, error)
}

// DropInFiles - файлы drop-in привязки приложений в каталогах юнитов пользователя.
type DropInFiles interface {
	List(home string, uid uint32) ([]userunit.DropIn, error)
	Write(home string, uid, gid uint32, dir string, data []byte) (bool, error)
	Remove(home string, uid uint32, dir string) (bool, error)
}

// EnvFiles - файл окружения менеджера пользователя (режим службы KDE): ведёт только ручной apply.
type EnvFiles interface {
	Write(home string, uid, gid uint32, data []byte) (bool, error)
	Remove(home string, uid uint32) (bool, error)
	ModTime(home string, uid uint32) (time.Time, error)
}

// Desktops - поиск ярлыков пользователя по окружению его менеджера (nil - умолчания XDG).
type Desktops interface {
	Scan(home string, uid uint32, env []string) (*desktop.Index, []error)
}

// Deps - всё, чем Run касается внешнего мира.
type Deps struct {
	Euid      int
	OwnerUID  uint32
	Lookup    config.Lookup
	LookupUID config.LookupUID
	Exits     Exits
	Net       Net
	WireGuard func(iface string) (wgdev.Device, error) // порт и адреса peer устройства WireGuard из ядра
	NFT       NFT
	Managers  UserManagers
	Units     UnitFiles
	DropIns   DropInFiles
	EnvFiles  EnvFiles
	Desktops  Desktops
	Cgroup    fs.FS // корень иерархии cgroup v2: поиск выпавших читает из него дерево пользователя
	SlicePath func(g config.Group) string
	Flags     Flags
	System    SystemManager
	Exe       func() (string, error)                                // реальный путь бинарника для хуков
	TrustPath func(path string) error                               // проверка бинарника для хуков
	LockWait  func(ctx context.Context, dir string) (func(), error) // блокировка с ожиданием для хуков и таймера
	Journal   bool                                                  // вывод идёт в журнал systemd: строки получают приоритет <4> и <5>
	Stdout    io.Writer
	Stderr    io.Writer
}

// Paths - файлы, с которыми работает Run.
type Paths struct {
	Config        string
	StateDir      string
	RtTablesRoot  string // корень, под которым лежат /etc/iproute2 и /usr/share/iproute2
	SystemDir     string // каталог юнитов и drop-in системного менеджера
	DispatcherDir string // каталог скриптов dispatcher NetworkManager
	RunDir        string // каталог признака события сети
}

// DefaultPaths - пути установленной утилиты.
func DefaultPaths() Paths {
	return Paths{
		Config: "/etc/per-app-routing/config.yaml", StateDir: "/var/lib/per-app-routing", RtTablesRoot: "/",
		SystemDir: "/etc/systemd/system", DispatcherDir: "/etc/NetworkManager/dispatcher.d", RunDir: "/run/per-app-routing",
	}
}

// SlicePath - путь slice группы в иерархии cgroup v2 пользовательского менеджера.
func SlicePath(g config.Group) string {
	return dropout.CgroupDir(g.UID) + "/" + userunit.UnitName(g.Name)
}

// Live - зависимости настоящей системы без выходов: их подставляет вызывающий.
func Live(exits Exits) Deps {
	return Deps{
		Euid:      os.Geteuid(),
		OwnerUID:  0,
		Lookup:    config.SystemLookup,
		LookupUID: config.SystemLookupUID,
		Exits:     exits,
		Net:       route.Live{},
		WireGuard: wgdev.Read,
		NFT:       liveNFT{},
		Managers:  liveManagers{runDir: "/run/user"},
		Units:     liveUnits{},
		DropIns:   liveDropIns{},
		EnvFiles:  liveEnvFiles{},
		Desktops:  liveDesktops{},
		Cgroup:    os.DirFS(nftmark.CgroupRoot),
		SlicePath: SlicePath,
		Flags:     userunit.LiveFlags(),
		System:    liveSystem{},
		Exe:       hooks.Exe,
		TrustPath: hooks.Trust,
		LockWait:  func(ctx context.Context, dir string) (func(), error) { return state.LockWait(ctx, dir, LockWaitLimit) },
		Journal:   liveJournal(),
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
	}
}

// journalStream сообщает, что JOURNAL_STREAM называет то же соединение (dev:ino), что и дескриптор вывода.
func journalStream(env string, dev, ino uint64) bool { return env == fmt.Sprintf("%d:%d", dev, ino) }

// liveJournal - stderr процесса подключён к журналу: сама JOURNAL_STREAM наследуется и процессами, чей stderr уже терминал.
func liveJournal() bool {
	env := os.Getenv("JOURNAL_STREAM")
	if env == "" {
		return false
	}
	var st unix.Stat_t
	if unix.Fstat(int(os.Stderr.Fd()), &st) != nil {
		return false
	}
	return journalStream(env, uint64(st.Dev), uint64(st.Ino)) // #nosec G115 -- dev и ino неотрицательны
}

// LockWaitLimit - сколько запуск из хука или таймера ждёт блокировку; связывающий предел - общий срок restore (60 с, cmd/pa restoreTimeout): блок уведомлений NotifyBlockLimit (20 с, идёт раньше) и это ожидание (30 с) оставляют сверке сети не меньше 10 с.
const LockWaitLimit = 30 * time.Second

type liveSystem struct{}

func (liveSystem) Dial(ctx context.Context) (Manager, error) {
	c, err := userunit.DialSystem(ctx)
	if err != nil {
		return nil, err
	}
	return c, nil
}

type liveNFT struct{}

func (liveNFT) CgroupID(path string) (uint64, error) {
	return nftmark.CgroupID(nftmark.CgroupRoot, path)
}

func (liveNFT) Marks() (map[string]nftmark.LoadedRule, []nftmark.Underlay, error) {
	c, err := nftables.New()
	if err != nil {
		return nil, nil, err
	}
	return nftmark.Loaded(c, MarkTable)
}

func (liveNFT) SetMarks(groups []nftmark.Group, guards []nftmark.Guard, underlay []nftmark.Underlay) error {
	c, err := nftables.New()
	if err != nil {
		return err
	}
	if len(groups) == 0 && len(guards) == 0 {
		return nftmark.Remove(c, MarkTable)
	}
	return nftmark.Apply(c, MarkTable, nftmark.CgroupRoot, groups, underlay, guards...)
}

func (liveNFT) Masq() ([]nftmasq.Entry, error) {
	c, err := nftables.New()
	if err != nil {
		return nil, err
	}
	return nftmasq.Loaded(c, NATTable)
}

func (liveNFT) SyncMasq(want []nftmasq.Entry) (bool, error) {
	c, err := nftables.New()
	if err != nil {
		return false, err
	}
	return nftmasq.Sync(c, NATTable, want)
}

type liveManagers struct{ runDir string }

func (l liveManagers) Dial(ctx context.Context, uid uint32) (Manager, error) {
	c, err := userunit.Dial(ctx, l.runDir, uid)
	if err != nil {
		return nil, err
	}
	return c, nil
}

type liveUnits struct{}

func (liveUnits) Write(home string, uid, gid uint32, group string) (bool, error) {
	return userunit.WriteSlice(home, uid, gid, group)
}

func (liveUnits) Check(home string, uid uint32, group string) (bool, error) {
	return userunit.CheckSlice(home, uid, group)
}

func (liveUnits) Remove(home string, uid uint32, group string) (bool, error) {
	return userunit.RemoveSlice(home, uid, group)
}

type liveDropIns struct{}

func (liveDropIns) List(home string, uid uint32) ([]userunit.DropIn, error) {
	return userunit.ListDropIns(home, uid)
}

func (liveDropIns) Write(home string, uid, gid uint32, dir string, data []byte) (bool, error) {
	return userunit.WriteDropIn(home, uid, gid, dir, data)
}

func (liveDropIns) Remove(home string, uid uint32, dir string) (bool, error) {
	return userunit.RemoveDropIn(home, uid, dir)
}

type liveEnvFiles struct{}

func (liveEnvFiles) Write(home string, uid, gid uint32, data []byte) (bool, error) {
	return userunit.WriteEnvFile(home, uid, gid, data)
}

func (liveEnvFiles) Remove(home string, uid uint32) (bool, error) {
	return userunit.RemoveEnvFile(home, uid)
}

func (liveEnvFiles) ModTime(home string, uid uint32) (time.Time, error) {
	return userunit.EnvFileModTime(home, uid)
}

type liveDesktops struct{}

func (liveDesktops) Scan(home string, uid uint32, env []string) (*desktop.Index, []error) {
	return desktop.Scan(home, uid, desktop.DirsFor(home, env), desktop.Resolver{})
}
