// Команда pa - маршрутизация по приложениям; интерфейс ещё не реализован.
package main

import (
	"fmt"
	"os"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	fmt.Fprintln(os.Stderr, "pa: интерфейс ещё не реализован; есть только pa version")
	os.Exit(2)
}
