package grouprun

import (
	"io/fs"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// waitExited ждёт выхода дочернего процесса, не забирая его статус (waitid с WNOWAIT): процесс остаётся зомби в своей cgroup, и её можно прочитать до cmd.Wait.
func waitExited(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			return err
		}
	}
}

// scopeNotCreated - systemd-run так и остался в cgroup pa run: scope не создан (он помещает себя в scope до исполнения команды). Cgroup не прочитана - ответ false: отказом код команды не подменяется.
func scopeNotCreated(proc fs.FS, self, child int) bool {
	a, errA := cgroupOf(proc, self)
	b, errB := cgroupOf(proc, child)
	return errA == nil && errB == nil && a == b
}

func cgroupOf(proc fs.FS, pid int) (string, error) {
	data, err := fs.ReadFile(proc, strconv.Itoa(pid)+"/cgroup")
	return strings.TrimSpace(string(data)), err
}
