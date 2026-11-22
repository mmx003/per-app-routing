#!/bin/sh
# Сборка dist/per-app-routing_<версия>_<arch>.deb из дерева: build.sh [версия] [amd64|arm64]; версия по умолчанию - файл VERSION корня, MAINTAINER и OUT - из окружения.
set -eu
umask 022
root=$(cd "$(dirname "$0")/../.." && pwd)
ver=${1:-$(cat "$root/VERSION")}
arch=${2:-amd64}
out=${OUT:-$root/dist}
maint=${MAINTAINER:-per-app-routing <per-app-routing@example.invalid>}
case $arch in amd64 | arm64) ;; *) echo "build.sh: архитектура $arch, нужна amd64 или arm64" >&2; exit 2 ;; esac
echo "$ver" | grep -Eq '^[0-9][A-Za-z0-9.+~]*$' || { echo "build.sh: версия '$ver' не годится для deb" >&2; exit 2; }
export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-$(git -C "$root" log -1 --format=%ct 2>/dev/null || date +%s)}"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
pkg=$stage/pkg
doc=$pkg/usr/share/doc/per-app-routing
mkdir -p "$pkg/DEBIAN" "$pkg/usr/bin" "$doc"
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOTOOLCHAIN=${GOTOOLCHAIN:-local} \
	go build -trimpath -ldflags "-s -w -X main.version=$ver" -o "$pkg/usr/bin/pa" ./cmd/pa)
chmod 0755 "$pkg/usr/bin/pa"
here=$root/packaging/deb
for s in postinst prerm postrm; do install -m 0755 "$here/$s" "$pkg/DEBIAN/$s"; done
{
	cat "$here/copyright"
	(cd "$root" && GOOS=linux GOARCH=$arch GOTOOLCHAIN=${GOTOOLCHAIN:-local} go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/pa) |
		sort -u | { echo "std@$(cd "$root" && go env GOVERSION) $(cd "$root" && go env GOROOT)"; cat; } |
		while read -r mod dir; do
			lic=$(find "$dir" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' -o -iname 'notice*' -o -iname 'patents*' \) | LC_ALL=C sort)
			[ -n "$lic" ] || { echo "build.sh: у $mod нет файла лицензии" >&2; exit 1; }
			for f in $lic; do printf '\n==== %s: %s ====\n\n' "$mod" "$(basename "$f")"; cat "$f"; done
		done
} >"$doc/copyright"
chmod 0644 "$doc/copyright"
install -m 0644 "$here/README.Debian" "$doc/README.Debian"
when=$(date -u -d "@$SOURCE_DATE_EPOCH" -R)
rev=$(git -C "$root" rev-parse --short HEAD 2>/dev/null || echo unknown)
printf 'per-app-routing (%s) unstable; urgency=medium\n\n  * Сборка из коммита %s.\n\n -- %s  %s\n' "$ver" "$rev" "$maint" "$when" |
	gzip -9n >"$doc/changelog.gz"
chmod 0644 "$doc/changelog.gz"
size=$(du -sk --exclude=DEBIAN "$pkg" | cut -f1)
cat >"$pkg/DEBIAN/control" <<EOF
Package: per-app-routing
Version: $ver
Architecture: $arch
Maintainer: $maint
Installed-Size: $size
Depends: systemd
Recommends: network-manager, sudo
Section: net
Priority: optional
Description: маршрутизация по приложениям для десктопа с NetworkManager
 Группа приложений ходит в сеть через выбранное соединение NetworkManager
 (VPN или другое), остальные программы - обычным маршрутом. pa без
 аргументов открывает интерфейс, sudo pa apply применяет конфиг
 /etc/per-app-routing/config.yaml, pa run запускает команду в группе.
EOF
find "$pkg" -type d -exec chmod 0755 {} +
find "$pkg" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
mkdir -p "$out"
deb=$out/per-app-routing_${ver}_$arch.deb
dpkg-deb --root-owner-group -Zxz --build "$pkg" "$deb" >/dev/null
echo "$deb"
