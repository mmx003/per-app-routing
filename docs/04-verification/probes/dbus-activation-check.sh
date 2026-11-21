#!/bin/bash
# Проба без root: где оказывается приложение с DBusActivatable=true, запущенное запускателем KDE, и кто живёт в dbus.service.
grep -h '^ExecStart\|^Exec' /usr/share/dbus-1/services/org.gnome.Characters.service
kioclient5 exec /usr/share/applications/org.gnome.Characters.desktop >/dev/null 2>&1 & sleep 4
for p in $(pgrep -f /usr/bin/gnome-characters); do echo "characters pid=$p cg=$(cut -d: -f3 /proc/$p/cgroup)"; done
pkill -f /usr/bin/gnome-characters
cg=$(systemctl --user show dbus.service -p ControlGroup --value)
echo "dbus.service ($cg):"; for p in $(cat /sys/fs/cgroup$cg/cgroup.procs); do echo "  $p $(ps -o comm= -p $p)"; done
echo "файлов активации с SystemdService: $(grep -l SystemdService /usr/share/dbus-1/services/*.service | wc -l) из $(ls /usr/share/dbus-1/services/*.service | wc -l)"
