// Package userunit пишет юнит slice группы в каталог пользователя от root и управляет им через менеджер пользователя по D-Bus.
package userunit

import (
	"fmt"

	"per-app-routing/internal/marker"
)

// UnitName - имя юнита slice группы.
func UnitName(group string) string { return group + ".slice" }

// FlagDir - каталог флагов «группа открыта»: /run/per-app-routing/open/<uid>/<группа>; slice стартует, только пока флаг есть (AssertPathExists).
const FlagDir = "/run/per-app-routing/open"

// FlagUserDir - каталог флагов групп пользователя uid.
func FlagUserDir(uid uint32) string { return fmt.Sprintf("%s/%d", FlagDir, uid) }

// FlagPath - путь флага группы пользователя uid.
func FlagPath(uid uint32, group string) string {
	return FlagUserDir(uid) + "/" + group
}

// SliceUnit - юнит slice группы пользователя uid: первая строка - маркер; AssertPathExists держит группу закрытой, пока pa не поставит флаг.
func SliceUnit(group string, uid uint32) []byte {
	return []byte(fmt.Sprintf(marker.Prefix+"slice группы %s; файл ведёт утилита\n"+
		"[Unit]\nDescription=per-app-routing group %s\nRefuseManualStop=yes\nAssertPathExists=%s\n"+
		"[Install]\nWantedBy=default.target\n", group, group, FlagPath(uid, group)))
}
