// Package route собирает таблицу группы и правила ip rule по намерению и сверяет их с системой через netlink.
package route

import (
	"fmt"
	"net"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// Proto - протокол (FRA_PROTOCOL и RTA_PROTOCOL), которым утилита метит свои правила и маршруты.
const Proto = 0xa5

// Intent - намерение для таблицы группы: куда копировать, какое устройство выход и нужна ли локальная сеть.
type Intent struct {
	Table    int
	ExitLink int // индекс устройства выхода; 0 - соединение не активно, default-маршрута нет
	LoLink   int // индекс lo: его маршруты не копируются
	LAN      bool
}

func isDefault(r netlink.Route) bool {
	if r.Dst == nil {
		return true
	}
	ones, _ := r.Dst.Mask.Size()
	return ones == 0
}

func zeroNet(family int) *net.IPNet {
	if family == netlink.FAMILY_V6 {
		return &net.IPNet{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)}
	}
	return &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)}
}

// connected: маршрут к подсети, подключённой напрямую; ядро показывает v4 как proto kernel scope link, а v6 - с scope global.
func connected(r netlink.Route, in Intent) bool {
	if r.Protocol != unix.RTPROT_KERNEL || r.Type != unix.RTN_UNICAST || r.LinkIndex == 0 || r.LinkIndex == in.LoLink || isDefault(r) {
		return false
	}
	return r.Family == netlink.FAMILY_V6 || r.Scope == netlink.SCOPE_LINK
}

// Desired - маршруты таблицы группы из основной таблицы: default-маршруты устройства выхода и при LAN подключённые подсети. Второй результат - предупреждения.
func Desired(main []netlink.Route, in Intent) (routes []netlink.Route, warnings []string) {
	for _, r := range main {
		switch {
		case isDefault(r):
			if in.ExitLink == 0 {
				continue
			}
			if len(r.MultiPath) > 0 {
				for _, nh := range r.MultiPath {
					if nh.LinkIndex == in.ExitLink {
						warnings = append(warnings, "многопутный default-маршрут не копируется")
						break
					}
				}
				continue
			}
			if r.LinkIndex == in.ExitLink {
				routes = append(routes, clone(r, in.Table))
			}
		case in.LAN && connected(r, in):
			routes = append(routes, clone(r, in.Table))
		}
	}
	return routes, warnings
}

func clone(r netlink.Route, table int) netlink.Route {
	c := netlink.Route{
		LinkIndex: r.LinkIndex,
		Scope:     r.Scope,
		Dst:       r.Dst,
		Src:       r.Src,
		Gw:        r.Gw,
		Protocol:  Proto,
		Priority:  r.Priority,
		Family:    r.Family,
		Table:     table,
		Type:      unix.RTN_UNICAST,
		Flags:     r.Flags & unix.RTNH_F_ONLINK,
	}
	if isDefault(r) {
		c.Dst = zeroNet(r.Family)
	}
	return c
}

// RouteKey - ключ маршрута при сверке.
func RouteKey(r netlink.Route) string {
	dst := "default"
	if !isDefault(r) {
		dst = r.Dst.String()
	}
	return fmt.Sprintf("%d|%s|%s|%d|%d|%d|%d|%s|%d", r.Family, dst, r.Gw, r.LinkIndex, r.Scope, r.Type, r.Priority, r.Src, r.Flags&unix.RTNH_F_ONLINK)
}

// DiffRoutes сравнивает желаемые маршруты с имеющимися: что добавить и что удалить; чужие (не Proto) маршруты не удаляются.
func DiffRoutes(want, have []netlink.Route) (add, del []netlink.Route) {
	wantKeys, haveKeys := map[string]bool{}, map[string]bool{}
	for _, r := range want {
		wantKeys[RouteKey(r)] = true
	}
	for _, r := range have {
		if r.Protocol != Proto {
			continue
		}
		k := RouteKey(r)
		haveKeys[k] = true
		if !wantKeys[k] {
			del = append(del, r)
		}
	}
	added := map[string]bool{}
	for _, r := range want {
		k := RouteKey(r)
		if !haveKeys[k] && !added[k] {
			added[k] = true
			add = append(add, r)
		}
	}
	return add, del
}

// WantedRules - правила группы для семейств: lookup с приоритетом P и при strict prohibit с приоритетом P+1.
func WantedRules(table, mark, prio int, strict bool, families []int) []netlink.Rule {
	var out []netlink.Rule
	for _, f := range families {
		lookup := netlink.NewRule()
		lookup.Family, lookup.Priority, lookup.Mark, lookup.Table, lookup.Protocol = f, prio, uint32(mark), table, Proto // #nosec G115 -- метка в диапазоне состояния
		out = append(out, *lookup)
		if strict {
			p := netlink.NewRule()
			p.Family, p.Priority, p.Mark, p.Type, p.Protocol = f, prio+1, uint32(mark), unix.RTN_PROHIBIT, Proto // #nosec G115 -- метка в диапазоне состояния
			out = append(out, *p)
		}
	}
	return out
}

// IsProhibit: свои правила prohibit ядро отдаёт с таблицей 0, а netlink не разбирает тип правила.
func IsProhibit(r netlink.Rule) bool { return r.Table == 0 && r.Protocol == Proto }

// RuleKey - ключ правила при сверке.
func RuleKey(r netlink.Rule) string {
	if IsProhibit(r) || r.Type == unix.RTN_PROHIBIT {
		return fmt.Sprintf("%d|%d|%#x|prohibit", r.Family, r.Priority, r.Mark)
	}
	return fmt.Sprintf("%d|%d|%#x|table %d", r.Family, r.Priority, r.Mark, r.Table)
}

// Own выбирает из правил свои правила метки: protocol Proto и эта метка без масок, кроме полной.
func Own(rules []netlink.Rule, mark uint32) []netlink.Rule {
	var out []netlink.Rule
	for _, r := range rules {
		if r.Protocol == Proto && r.Mark == mark && (r.Mask == nil || *r.Mask == 0xffffffff) {
			out = append(out, r)
		}
	}
	return out
}

// DiffRules сравнивает желаемые правила со своими имеющимися: что добавить (lookup раньше prohibit) и что снять.
func DiffRules(want, have []netlink.Rule) (add, del []netlink.Rule) {
	wantKeys, haveKeys := map[string]bool{}, map[string]bool{}
	for _, r := range want {
		wantKeys[RuleKey(r)] = true
	}
	for _, r := range have {
		k := RuleKey(r)
		haveKeys[k] = true
		if !wantKeys[k] {
			del = append(del, r)
		}
	}
	for _, r := range want {
		if !haveKeys[RuleKey(r)] {
			add = append(add, r)
		}
	}
	return add, del
}
