// Package userunit пишет юнит slice группы в каталог пользователя от root и управляет им через менеджер пользователя по D-Bus.
package userunit

import (
	"bytes"
	"fmt"
)

const ownPrefix = "# per-app-routing: "

// UnitName - имя юнита slice группы.
func UnitName(group string) string { return group + ".slice" }

// FlagDir - каталог флагов «группа открыта»: /run/per-app-routing/open/<uid>/<группа>. Slice стартует, только пока флаг есть (AssertPathExists): флаг ставит pa после того, как для slice готовы ip rule, таблица и правило метки.
const FlagDir = "/run/per-app-routing/open"

// FlagPath - путь флага группы пользователя uid.
func FlagPath(uid uint32, group string) string {
	return fmt.Sprintf("%s/%d/%s", FlagDir, uid, group)
}

// SliceUnit - юнит slice группы пользователя uid: первая строка - маркер; AssertPathExists держит группу закрытой, пока pa не поставит флаг.
func SliceUnit(group string, uid uint32) []byte {
	return []byte(fmt.Sprintf(ownPrefix+"slice группы %s; файл ведёт утилита\n"+
		"[Unit]\nDescription=per-app-routing group %s\nRefuseManualStop=yes\nAssertPathExists=%s\n"+
		"[Install]\nWantedBy=default.target\n", group, group, FlagPath(uid, group)))
}

// IsOwn сообщает, что файл начинается с маркера утилиты.
func IsOwn(data []byte) bool { return bytes.HasPrefix(data, []byte(ownPrefix)) }
