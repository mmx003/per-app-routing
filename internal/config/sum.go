package config

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// NoFile - значение --expect, когда файла конфига нет.
const NoFile = "none"

// Sum - значение --expect для содержимого файла: sha256 в hex, а при exists=false - NoFile. Одно место протокола между интерфейсом и `pa apply --from-stdin`: формат и алгоритм меняются здесь.
func Sum(data []byte, exists bool) string {
	if !exists {
		return NoFile
	}
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

var expectForm = regexp.MustCompile("^(?i:" + NoFile + "|[0-9a-f]{64})$")

// ValidExpect - строка имеет форму значения --expect (NoFile либо 64 шестнадцатеричных знака, любой регистр).
func ValidExpect(s string) bool { return expectForm.MatchString(s) }
