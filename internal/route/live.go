package route

import (
	"fmt"

	"github.com/vishvananda/netlink"
)

// Live - netlink текущего net namespace процесса.
type Live struct{}

// Rules - ip rule семейства.
func (Live) Rules(family int) ([]netlink.Rule, error) {
	r, err := netlink.RuleListFiltered(family, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("ip rule семейства %d: %w", family, err)
	}
	return r, nil
}

// RuleAdd добавляет правило.
func (Live) RuleAdd(r netlink.Rule) error { return netlink.RuleAdd(&r) }

// RuleDel снимает правило.
func (Live) RuleDel(r netlink.Rule) error { return netlink.RuleDel(&r) }

// Routes - маршруты таблицы семейства; таблица 0 - основная.
func (Live) Routes(family, table int) ([]netlink.Route, error) {
	if table == 0 {
		return netlink.RouteListFiltered(family, &netlink.Route{}, 0)
	}
	return netlink.RouteListFiltered(family, &netlink.Route{Table: table}, netlink.RT_FILTER_TABLE)
}

// Tables - номера таблиц, в которых есть маршруты семейства.
func (Live) Tables(family int) (map[int]bool, error) {
	out := map[int]bool{}
	err := netlink.RouteListFilteredIter(family, &netlink.Route{}, netlink.RT_FILTER_TABLE, func(r netlink.Route) bool {
		out[r.Table] = true
		return true
	})
	if err != nil {
		return nil, fmt.Errorf("таблицы маршрутов семейства %d: %w", family, err)
	}
	return out, nil
}

// RouteAdd добавляет маршрут с NLM_F_APPEND: подсети fe80::/64 разных устройств совпадают по префиксу и метрике.
func (Live) RouteAdd(r netlink.Route) error { return netlink.RouteAppend(&r) }

// RouteDel удаляет маршрут.
func (Live) RouteDel(r netlink.Route) error { return netlink.RouteDel(&r) }

// LinkIndex - индекс устройства по имени.
func (Live) LinkIndex(name string) (int, error) {
	l, err := netlink.LinkByName(name)
	if err != nil {
		return 0, err
	}
	return l.Attrs().Index, nil
}
