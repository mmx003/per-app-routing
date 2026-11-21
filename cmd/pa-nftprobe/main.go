// Команда pa-nftprobe - живая проверка google/nftables: загрузка правила метки и его сверка со slice (нужен root).
package main

import (
	"fmt"
	"os"
	"strconv"

	"github.com/google/nftables"

	"per-app-routing/internal/nftmark"
)

const usage = "использование: pa-nftprobe load|check <таблица> <группа> <путь slice> <метка>"

func main() {
	if len(os.Args) != 6 {
		fail(2, usage)
	}
	mark, err := strconv.ParseUint(os.Args[5], 0, 32)
	if err != nil {
		fail(2, usage)
	}
	table := os.Args[2]
	groups := []nftmark.Group{{Name: os.Args[3], Path: os.Args[4], Mark: uint32(mark)}}
	c, err := nftables.New()
	if err != nil {
		fail(1, err.Error())
	}
	switch os.Args[1] {
	case "load":
		if err := nftmark.Apply(c, table, nftmark.CgroupRoot, groups, nil); err != nil {
			fail(1, "загрузка: "+err.Error())
		}
		fmt.Println("загружено")
	case "check":
		st, err := nftmark.Check(c, table, nftmark.CgroupRoot, groups)
		if err != nil {
			fail(1, "сверка: "+err.Error())
		}
		for _, s := range st {
			fmt.Printf("%s: в правиле %d, slice %d, устарело %v\n", s.Group, s.Loaded, s.Current, s.Stale())
			if s.Stale() {
				os.Exit(3)
			}
		}
	default:
		fail(2, usage)
	}
}

func fail(code int, msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(code)
}
