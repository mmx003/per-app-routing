// Package marker - единственное определение метки «файл ведёт утилита»: по ней apply отличает свои файлы (юниты slice, хуки) от чужих и решает, можно ли их перезаписать или удалить.
package marker

import "bytes"

// Prefix - начало строки-метки.
const Prefix = "# per-app-routing: "

// IsOwn сообщает, что первая строка data - метка утилиты.
func IsOwn(data []byte) bool {
	first, _, _ := bytes.Cut(data, []byte("\n"))
	return bytes.HasPrefix(first, []byte(Prefix))
}
