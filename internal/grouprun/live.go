package grouprun

import (
	"context"
	"os"
	"os/user"
	"strconv"

	"per-app-routing/internal/userunit"
)

// systemdRunPath - systemd-run по фиксированному пути, как busctl у apply: не из PATH пользователя.
const systemdRunPath = "/usr/bin/systemd-run"

// Live - зависимости настоящей системы.
func Live() Deps {
	return Deps{
		UID:   uint32(os.Getuid()), // #nosec G115 -- uid неотрицателен
		Pid:   os.Getpid(),
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Path: os.Getenv("PATH"), SystemdRun: systemdRunPath,
		Proc: os.DirFS("/proc"), Cgroup: os.DirFS("/sys/fs/cgroup"),
		User: func(uid uint32) (string, string, error) {
			u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
			if err != nil {
				return "", "", err
			}
			return u.Username, u.HomeDir, nil
		},
		Dial: func(ctx context.Context, uid uint32) (Manager, error) {
			c, err := userunit.Dial(ctx, "/run/user", uid)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		FlagErr: func(uid uint32, group string) error {
			_, err := os.Stat(userunit.FlagPath(uid, group))
			return err
		},
	}
}
