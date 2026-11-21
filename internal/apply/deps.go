// Package apply приводит систему к группам из конфига: slice, правило метки nft, ip rule, таблица группы и masquerade.
package apply

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/google/nftables"
	"github.com/vishvananda/netlink"

	"per-app-routing/internal/config"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nftmasq"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/route"
	"per-app-routing/internal/userunit"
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
	Marks() (map[string]nftmark.LoadedRule, error)
	SetMarks(groups []nftmark.Group) error
	Masq() ([]nftmasq.Entry, error)
	SyncMasq(want []nftmasq.Entry) (bool, error)
}

// Manager - менеджер systemd одного пользователя.
type Manager interface {
	Reload(ctx context.Context) error
	Status(ctx context.Context, unit string) (userunit.Status, error)
	Enable(ctx context.Context, unit string) error
	Disable(ctx context.Context, unit string) error
	Start(ctx context.Context, unit string) error
	Close()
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

// Deps - всё, чем Run касается внешнего мира.
type Deps struct {
	Euid      int
	OwnerUID  uint32
	Lookup    config.Lookup
	LookupUID config.LookupUID
	Exits     Exits
	Net       Net
	NFT       NFT
	Managers  UserManagers
	Units     UnitFiles
	SlicePath func(g config.Group) string
	Stdout    io.Writer
	Stderr    io.Writer
}

// Paths - файлы, с которыми работает Run.
type Paths struct {
	Config       string
	StateDir     string
	RtTablesRoot string // корень, под которым лежат /etc/iproute2 и /usr/share/iproute2
}

// DefaultPaths - пути установленной утилиты.
func DefaultPaths() Paths {
	return Paths{Config: "/etc/per-app-routing/config.yaml", StateDir: "/var/lib/per-app-routing", RtTablesRoot: "/"}
}

// SlicePath - путь slice группы в иерархии cgroup v2 пользовательского менеджера.
func SlicePath(g config.Group) string {
	return fmt.Sprintf("user.slice/user-%d.slice/user@%d.service/%s", g.UID, g.UID, userunit.UnitName(g.Name))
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
		NFT:       liveNFT{},
		Managers:  liveManagers{runDir: "/run/user"},
		Units:     liveUnits{},
		SlicePath: SlicePath,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
	}
}

type liveNFT struct{}

func (liveNFT) CgroupID(path string) (uint64, error) {
	return nftmark.CgroupID(nftmark.CgroupRoot, path)
}

func (liveNFT) Marks() (map[string]nftmark.LoadedRule, error) {
	c, err := nftables.New()
	if err != nil {
		return nil, err
	}
	return nftmark.Loaded(c, MarkTable)
}

func (liveNFT) SetMarks(groups []nftmark.Group) error {
	c, err := nftables.New()
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		return nftmark.Remove(c, MarkTable)
	}
	return nftmark.Apply(c, MarkTable, nftmark.CgroupRoot, groups)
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
