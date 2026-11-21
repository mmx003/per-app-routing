#!/bin/bash
# Проба без root: drop-in для юнитов автозапуска, экранированного id и scope Chrome при запуске не из меню.
D=$(mktemp -d)
U=~/.config/systemd/user; CG=/sys/fs/cgroup
cg(){ systemctl --user show "$1" -p ControlGroup --value; }
mkdir -p "$U/app-pacheck@.service.d" "$U/app-gnome-org.pa\\x2dcheck-.scope.d"
printf '[Service]\nSlice=pacheck.slice\n' > "$U/app-pacheck@.service.d/90-test.conf"
printf '[Scope]\nSlice=pacheck.slice\n' > "$U/app-gnome-org.pa\\x2dcheck-.scope.d/90-test.conf"
systemctl --user daemon-reload
systemd-run --user --quiet --unit='app-pacheck@autostart.service' -p Slice=app.slice sleep 15
echo "autostart-like service: $(cg 'app-pacheck@autostart.service')"
systemd-run --user --quiet --scope --unit='app-gnome-org.pa\x2dcheck-4242.scope' sleep 1 &
sleep 0.5; echo "gnome-like scope (escaped dash): $(cg 'app-gnome-org.pa\x2dcheck-4242.scope')"; wait
systemctl --user stop 'app-pacheck@autostart.service'
rm -rf "$U/app-pacheck@.service.d" "$U/app-gnome-org.pa\\x2dcheck-.scope.d"; systemctl --user daemon-reload
for envd in "" "CHROME_DESKTOP=patest.desktop"; do
  before=$(systemctl --user list-units --no-legend --plain 'app-*' | awk '{print $1}' | sort)
  env $envd google-chrome-stable --headless=new --user-data-dir="$D/chr" --no-first-run about:blank >/dev/null 2>&1 & pid=$!
  sleep 4
  after=$(systemctl --user list-units --no-legend --plain 'app-*' | awk '{print $1}' | sort)
  echo "chrome [${envd:-без CHROME_DESKTOP}] pid=$pid cgroup=$(cut -d: -f3 /proc/$pid/cgroup) new units: $(comm -13 <(echo "$before") <(echo "$after") | tr '\n' ' ')"
  kill $pid 2>/dev/null; wait $pid 2>/dev/null; sleep 1
done
rm -rf "$D/chr"
