package draft

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"per-app-routing/internal/config"
)

// Render - содержимое файла конфига с правками черновика. Правка идёт по строкам, а не перекодированием дерева: чужие группы, свои без правок, комментарии и пустые строки остаются байт в байт, удалённая своя группа вырезается, изменённая переписывается, новые идут в конец списка групп. Без правок - прочитанный файл как есть. Инвариант: config.Parse(Render()) даёт свои группы черновика и чужие группы файла.
func (d *Draft) Render() ([]byte, error) {
	var added []Group
	for _, n := range d.order {
		if _, inFile := d.fileGroup(n); inFile {
			continue
		}
		if e := d.edits[n]; e != nil {
			added = append(added, *e)
		}
	}
	if len(d.edits) == 0 {
		return slices.Clone(d.base), nil
	}
	if !d.exists || len(bytes.TrimSpace(d.base)) == 0 {
		return []byte("groups:\n" + groupsText(added, "  ", "    ")), nil
	}
	text := string(d.base)
	doc, err := parseDoc(text)
	if err != nil {
		return nil, err
	}
	gk, gv := groupsNode(doc)
	if gk == nil {
		return nil, errors.New("в файле нет ключа groups")
	}
	if gv.Kind == yaml.MappingNode && gv.Style&yaml.FlowStyle != 0 && len(gv.Content) > 0 {
		if text, err = blockGroups(text, doc, gk, gv); err != nil {
			return nil, err
		}
		if doc, err = parseDoc(text); err != nil {
			return nil, err
		}
		gk, gv = groupsNode(doc)
	}
	lines := splitLines(text)
	if gv.Kind != yaml.MappingNode || len(gv.Content) == 0 {
		// groups пуст (null или {}): строка ключа заменяется.
		i := gk.Line - 1
		return []byte(strings.Join(lines[:i], "") + "groups:" + lineComment(lines[i]) + "\n" + groupsText(added, "  ", "    ") + strings.Join(lines[i+1:], "")), nil
	}
	return []byte(d.splice(lines, doc, gk, gv, added)), nil
}

func parseDoc(text string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("файл не отображение")
	}
	return &doc, nil
}

func groupsNode(doc *yaml.Node) (key, val *yaml.Node) {
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value == "groups" {
			return top.Content[i], top.Content[i+1]
		}
	}
	return nil, nil
}

// nextTopLine - строка (с 1) следующего после groups ключа верхнего уровня; 0 - groups последний.
func nextTopLine(doc *yaml.Node, gk *yaml.Node) int {
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if k := top.Content[i]; k.Line > gk.Line {
			return k.Line
		}
	}
	return 0
}

// blockGroups перекодирует блок groups, записанный в поточном стиле, в блочный (yaml.v3, отступ 2): комментарии сохраняются, вид строк блока меняется.
func blockGroups(text string, doc *yaml.Node, gk, gv *yaml.Node) (string, error) {
	var unflow func(n *yaml.Node)
	unflow = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
			n.Style &^= yaml.FlowStyle
		}
		for _, c := range n.Content {
			unflow(c)
		}
	}
	unflow(gv)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{gk, gv}}); err != nil {
		return "", err
	}
	_ = enc.Close()
	lines := splitLines(text)
	end := len(lines)
	if n := nextTopLine(doc, gk); n > 0 {
		end = n - 1
	}
	return strings.Join(lines[:gk.Line-1], "") + buf.String() + strings.Join(lines[end:], ""), nil
}

// splitLines делит текст на строки с их переводами строки (последняя может быть без него).
func splitLines(text string) []string { return strings.SplitAfter(text, "\n") }

var trailingComment = regexp.MustCompile(`\s+#.*$`)

// lineComment - хвостовой комментарий строки ключа groups (с пробелами перед ним) либо пусто.
func lineComment(l string) string {
	_, rest, _ := strings.Cut(l, ":")
	return trailingComment.FindString(strings.TrimRight(rest, "\r\n"))
}

func isComment(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "#") }

// leadingSpaces - число ведущих пробелов и табуляций строки.
func leadingSpaces(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }

func blankOrComment(l string) bool {
	t := strings.TrimSpace(l)
	return t == "" || strings.HasPrefix(t, "#")
}

func withNL(l string) string {
	if strings.HasSuffix(l, "\n") {
		return l
	}
	return l + "\n"
}

// splice собирает файл: группы блочного отображения groups разобраны по диапазонам строк.
func (d *Draft) splice(lines []string, doc *yaml.Node, gk, gv *yaml.Node, added []Group) string {
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	type entry struct {
		name                    string
		col                     int // отступ ключа группы
		head, start, body, tail int // [head, start) - комментарии вплотную над ключом, [start, body) - сама группа, [body, tail) - пустые и прочие комментарии перед следующей
	}
	var es []entry
	for i := 0; i+1 < len(gv.Content); i += 2 {
		es = append(es, entry{name: gv.Content[i].Value, col: gv.Content[i].Column - 1, start: gv.Content[i].Line - 1})
	}
	blockEnd := len(lines)
	if n := nextTopLine(doc, gk); n > 0 && n-1 < blockEnd {
		blockEnd = n - 1
	}
	for i := range es {
		es[i].tail = blockEnd
		if i+1 < len(es) {
			es[i].tail = es[i+1].start
		}
		es[i].body = es[i].tail
		for es[i].body > es[i].start+1 && blankOrComment(lines[es[i].body-1]) {
			es[i].body--
		}
	}
	for i := range es {
		// комментарии вплотную над ключом уходят с группой, кроме глубже ключа: это закомментированное поле предыдущей
		floor := gk.Line
		if i > 0 {
			floor = es[i-1].body
		}
		es[i].head = es[i].start
		for es[i].head > floor && isComment(lines[es[i].head-1]) && leadingSpaces(lines[es[i].head-1]) <= es[i].col {
			es[i].head--
		}
	}
	indent := strings.Repeat(" ", gv.Content[0].Column-1)
	child := indent + "  "
	if v := gv.Content[1]; v.Kind == yaml.MappingNode && v.Style&yaml.FlowStyle == 0 && len(v.Content) > 0 {
		child = strings.Repeat(" ", v.Content[0].Column-1)
	}
	var b strings.Builder
	b.WriteString(strings.Join(lines[:es[0].head], ""))
	kept := 0
	for i, e := range es {
		edit, edited := d.edits[e.name]
		_, own := d.fileGroup(e.name)
		replaced := edited && own
		switch {
		case replaced && edit == nil:
			// группа удалена вместе с комментариями над ключом; остальное между группами остаётся
		case replaced:
			b.WriteString(strings.Join(lines[e.head:e.start], "") + groupsText([]Group{*edit}, indent, child))
			kept++
		default:
			b.WriteString(withNL(strings.Join(lines[e.head:e.body], "")))
			kept++
		}
		if i == len(es)-1 && len(added) > 0 {
			b.WriteString(groupsText(added, indent, child))
			kept += len(added)
		}
		next := e.tail
		if i+1 < len(es) {
			next = es[i+1].head
		}
		b.WriteString(strings.Join(lines[e.body:next], ""))
	}
	b.WriteString(strings.Join(lines[blockEnd:], ""))
	out := b.String()
	if kept == 0 {
		// все группы удалены: groups: {} (null Parse не принял бы за пустой набор)
		ls := splitLines(out)
		i := gk.Line - 1
		return strings.Join(ls[:i], "") + "groups: {}" + lineComment(ls[i]) + "\n" + strings.Join(ls[i+1:], "")
	}
	return out
}

// groupsText - тексты групп в блочном стиле: ключи в порядке user, exit, lan, strict, apps, prefixes; пустые apps и prefixes не пишутся.
func groupsText(gs []Group, indent, child string) string {
	var b strings.Builder
	for _, g := range gs {
		fmt.Fprintf(&b, "%s%s:\n", indent, g.Name)
		fmt.Fprintf(&b, "%suser: %s\n%sexit: %s\n%slan: %t\n%sstrict: %t\n", child, quote(g.User), child, quote(g.Exit), child, g.LAN, child, g.Strict)
		if len(g.Apps) > 0 {
			fmt.Fprintf(&b, "%sapps: %s\n", child, flowList(g.Apps))
		}
		if len(g.Prefixes) > 0 {
			fmt.Fprintf(&b, "%sprefixes: %s\n", child, flowList(g.Prefixes))
		}
	}
	return b.String()
}

func flowList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = quote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// quote - строка в одинарных кавычках через yaml.v3 (\ остаётся буквально, `'` удваивается); значение, которое в одинарных не записать (непечатаемые знаки), кодировщик пишет в двойных.
func quote(s string) string {
	out, err := yaml.Marshal(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s, Style: yaml.SingleQuotedStyle})
	if err != nil {
		return fmt.Sprintf("%q", s)
	}
	return strings.TrimRight(string(out), "\n")
}

// Validate проверяет черновик теми же правилами, что apply проверяет конфиг: Render и config.Parse с поиском пользователя; ошибки - как у Parse (файл:строка:столбец), слишком большой текст - ошибка размера.
func (d *Draft) Validate() []error {
	data, err := d.Render()
	if err != nil {
		return []error{&config.Error{Path: d.path, Msg: err.Error()}}
	}
	if len(data) > config.MaxSize {
		return []error{&config.Error{Path: d.path, Msg: fmt.Sprintf("размер больше %d байт", config.MaxSize)}}
	}
	_, errs := config.Parse(d.path, data, d.lookup)
	return errs
}
