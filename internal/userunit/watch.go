package userunit

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	godbus "github.com/godbus/dbus/v5"
)

// UnitEvent - сигнал менеджера о юните, по которому стоит проверить его процессы: юнит появился (UnitNew) или перешёл в active.
type UnitEvent struct {
	Name string
	New  bool // UnitNew; иначе - переход ActiveState в active
}

const (
	managerIface = systemdDest + ".Manager"
	unitIface    = systemdDest + ".Unit"
	propsIface   = "org.freedesktop.DBus.Properties"
	unitPathBase = systemdPath + "/unit/"
)

// Watch подписывает соединение на сигналы менеджера о юнитах: UnitNew и PropertiesChanged с переходом ActiveState в active. Опроса и таймера нет; канал закрывается, когда соединение закрыто (менеджер перезапущен) или отменён ctx. Подписка идёт по закрытому сокету менеджера: он шлёт сигналы подключённым безусловно, Subscribe - как у systemctl monitor.
func (m *Client) Watch(ctx context.Context) (<-chan UnitEvent, error) {
	if m.bus == nil {
		return nil, errors.New("соединение с менеджером не хранит шину")
	}
	raw := make(chan *godbus.Signal, 64)
	m.bus.Signal(raw)
	cctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	if err := m.bus.Object(systemdDest, systemdPath).CallWithContext(cctx, managerIface+".Subscribe", 0).Err; err != nil && !isAlreadySubscribed(err) {
		m.bus.RemoveSignal(raw)
		return nil, err
	}
	out := make(chan UnitEvent, 64)
	go func() {
		defer close(out)
		defer m.bus.RemoveSignal(raw)
		for {
			select {
			case s, ok := <-raw:
				if !ok {
					return
				}
				ev, ok := unitEventOf(s)
				if !ok {
					continue
				}
				select {
				case out <- ev:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func isAlreadySubscribed(err error) bool {
	var de godbus.Error
	return errors.As(err, &de) && de.Name == systemdDest+".AlreadySubscribed"
}

// unitEventOf разбирает сигнал менеджера; ok=false - сигнал не о появлении юнита и не о переходе в active.
func unitEventOf(s *godbus.Signal) (UnitEvent, bool) {
	switch s.Name {
	case managerIface + ".UnitNew":
		name, _ := firstString(s.Body)
		return UnitEvent{Name: name, New: true}, name != ""
	case propsIface + ".PropertiesChanged":
		if len(s.Body) < 3 {
			return UnitEvent{}, false
		}
		if iface, _ := s.Body[0].(string); iface != unitIface {
			return UnitEvent{}, false
		}
		esc, ok := strings.CutPrefix(string(s.Path), unitPathBase)
		if !ok {
			return UnitEvent{}, false
		}
		changed, _ := s.Body[1].(map[string]godbus.Variant)
		invalidated, _ := s.Body[2].([]string)
		active := false
		if v, ok := changed["ActiveState"]; ok {
			state, _ := v.Value().(string)
			active = state == "active"
		} else {
			// Свойство названо без значения: прочитать его нельзя, проверка юнита дешевле пропуска.
			active = slices.Contains(invalidated, "ActiveState")
		}
		name := busUnescape(esc)
		return UnitEvent{Name: name}, active && name != ""
	}
	return UnitEvent{}, false
}

func firstString(body []any) (string, bool) {
	if len(body) == 0 {
		return "", false
	}
	s, ok := body[0].(string)
	return s, ok
}

// busUnescape обращает экранирование имени в пути объекта D-Bus (sd_bus_path_encode): _XX - байт, одиночный _ - пустое имя.
func busUnescape(p string) string {
	if p == "_" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] == '_' && i+2 < len(p) {
			if v, err := strconv.ParseUint(p[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(p[i])
	}
	return b.String()
}
