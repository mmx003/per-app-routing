package state

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrExhausted - в диапазоне нет свободного номера.
var ErrExhausted = errors.New("свободные номера кончились")

type markMask struct{ mark, mask uint32 }

// Occupied - номера, занятые в системе чужими объектами.
type Occupied struct {
	Tables map[int]bool
	Prios  map[int]bool
	marks  []markMask
}

// NewOccupied - занятые по умолчанию: таблицы 0 и 253-255.
func NewOccupied() *Occupied {
	o := &Occupied{Tables: map[int]bool{}, Prios: map[int]bool{}}
	for _, t := range []int{0, 253, 254, 255} {
		o.Tables[t] = true
	}
	return o
}

// AddRule учитывает чужое правило ip rule: таблицу, приоритет и метку под маской (nil - вся метка).
func (o *Occupied) AddRule(table, prio int, mark uint32, mask *uint32) {
	o.Tables[table] = true
	o.Prios[prio] = true
	if mark == 0 && mask == nil {
		return
	}
	m := uint32(0xffffffff)
	if mask != nil {
		m = *mask
	}
	o.marks = append(o.marks, markMask{mark, m})
}

// MarkTaken сообщает, что метка попадает под селектор какого-либо чужого правила.
func (o *Occupied) MarkTaken(mark uint32) bool {
	for _, mm := range o.marks {
		if mark&mm.mask == mm.mark {
			return true
		}
	}
	return false
}

// AddRtTables читает имена таблиц iproute2 под корнем root и учитывает их номера; неразборные строки пропускаются.
func (o *Occupied) AddRtTables(root string) error {
	var files []string
	for _, base := range []string{"etc/iproute2", "usr/share/iproute2"} {
		files = append(files, filepath.Join(root, base, "rt_tables"))
		d, err := filepath.Glob(filepath.Join(root, base, "rt_tables.d", "*.conf"))
		if err != nil {
			return err
		}
		files = append(files, d...)
	}
	for _, f := range files {
		if err := o.addRtTablesFile(f); err != nil {
			return err
		}
	}
	return nil
}

func (o *Occupied) addRtTablesFile(path string) error {
	f, err := os.Open(path) // #nosec G304 -- файлы iproute2 под заданным корнем
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("rt_tables: %w", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		n, err := strconv.ParseInt(fields[0], 0, 32)
		if err != nil || n < 0 {
			continue
		}
		o.Tables[int(n)] = true
	}
	return sc.Err()
}

// Allocate выбирает наименьшие свободные таблицу, метку и приоритет P (P и P+1 свободны оба) для новой группы.
func Allocate(occ *Occupied, st State) (table int, mark uint32, prio int, err error) {
	usedT, usedM, usedP := map[int]bool{}, map[uint32]bool{}, map[int]bool{}
	for _, g := range st.Groups {
		usedT[g.Table], usedM[g.Mark] = true, true
		usedP[g.Priority], usedP[g.Priority+1] = true, true
	}
	table = -1
	for t := TableMin; t <= TableMax; t++ {
		if !occ.Tables[t] && !usedT[t] {
			table = t
			break
		}
	}
	prio = -1
	for p := PriorityMin; p <= PriorityMax; p += 2 {
		if !occ.Prios[p] && !occ.Prios[p+1] && !usedP[p] && !usedP[p+1] {
			prio = p
			break
		}
	}
	found := false
	for m := uint32(MarkMin); m <= MarkMax; m++ {
		if !occ.MarkTaken(m) && !usedM[m] {
			mark, found = m, true
			break
		}
	}
	switch {
	case table < 0:
		return 0, 0, 0, fmt.Errorf("таблица [%d,%d]: %w", TableMin, TableMax, ErrExhausted)
	case prio < 0:
		return 0, 0, 0, fmt.Errorf("приоритет [%d,%d]: %w", PriorityMin, PriorityMax, ErrExhausted)
	case !found:
		return 0, 0, 0, fmt.Errorf("метка [%#x,%#x]: %w", MarkMin, MarkMax, ErrExhausted)
	}
	return table, mark, prio, nil
}
