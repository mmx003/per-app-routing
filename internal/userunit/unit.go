// Package userunit пишет юнит slice группы в каталог пользователя от root и управляет им через менеджер пользователя по D-Bus.
package userunit

import (
	"bytes"
	"fmt"
)

const ownPrefix = "# per-app-routing: "

// UnitName - имя юнита slice группы.
func UnitName(group string) string { return group + ".slice" }

// SliceUnit - содержимое юнита slice группы: первая строка - маркер, по нему утилита узнаёт свой файл.
func SliceUnit(group string) []byte {
	return []byte(fmt.Sprintf(ownPrefix+"slice группы %s; файл ведёт утилита\n"+
		"[Unit]\nDescription=per-app-routing group %s\nRefuseManualStop=yes\n"+
		"[Install]\nWantedBy=default.target\n", group, group))
}

// IsOwn сообщает, что файл начинается с маркера утилиты.
func IsOwn(data []byte) bool { return bytes.HasPrefix(data, []byte(ownPrefix)) }
