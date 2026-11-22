---
status: review
date: 2026-11-21
relates_to: BR-003, ADR-0001, ADR-0002, ADR-0003, ADR-0004, NFR-001, NFR-002, NFR-003, OQ-1
---

# Проверка рисков механизма группы - 2026-11-21

Окружение: Kubuntu (KDE Plasma 5.27, X11), ядро 7.0, systemd 255, nftables 1.0.9, snapd 2.78.
Скрипты проверок - `probes/`; запускаются повторно без правки сети хоста.

| # | Риск | Как проверено | Результат | Решение |
|---|---|---|---|---|
| 1 | Правило nft на несуществующий slice | `probes/nft-slice-check.sh`, этап 1 (root, счётчики в отдельной таблице) | Правило не загружается: `cgroupv2 path fails` | Slice группы - постоянный юнит, стартует до загрузки правил (ADR-0001, п. 6) |
| 2 | Верный `level` в `socket cgroupv2` | `probes/nft-slice-check.sh`, этап 2 | `level 4` совпадает, `level 5` - никогда | `level 4` - глубина пути slice (ADR-0001, п. 4) |
| 3 | Snap уходит из группы | `probes/snap-slice-check.sh` (без root) | Обёртка `systemd-run`: мимо (`app.slice/snap.…`); drop-in `Slice=` по префиксу scope: в группе; discord, telegram-desktop, datagrip (classic) | Drop-in по префиксу (ADR-0001, п. 8) |
| 4 | Приложение из меню рабочего стола без правки ярлыка | `probes/menu-slice-check.sh` (без root, KWrite через `kioclient5 exec` - запускатель KDE, как меню) | Без настройки `app.slice/app-org.kde.kwrite-<uuid>.scope`; с drop-in `app-org.kde.kwrite-.scope.d` - `pacheck.slice/…` | Drop-in по префиксу scope для всех приложений, ярлыки не меняются - решение оператора 2026-11-21 (ADR-0001, п. 3) |
| 5 | Хук NetworkManager не получает событий VPN `openconnect` | Действующий хук `/etc/NetworkManager/dispatcher.d/50-nuget-bypass-vpn` реагирует на `vpn-up`/`vpn-down`; его маршруты (`87.250.224.0/19 via 192.168.1.1`) стоят в системе | События доходят | Хук остаётся основным триггером (ADR-0003) |
| 6 | `google/nftables` не выражает `socket cgroupv2` | Исходник `expr/socket.go`; `probes/route-netns-check.sh` с `PA_NFTPROBE=bin/pa-nftprobe` (root): правило загружает `internal/nftmark`; тест `TestApplyCheckKernelRoundTrip` (без root, свой user+net namespace) | Загрузка работает: `nft` показывает `socket cgroupv2 level 4 "<путь>" … meta mark set 0x64 comment "grp"`, счётчики этапов 1-11 те же, что с `nft`. Чтение - нет: v0.3.0 и `main` (2026-11-18) выражение `socket` из ядра не разбирают и молча отбрасывают; id cgroup остаётся в 8-байтовом сравнении | ADR-0004, п. 3 в силе; сверка берёт id из сравнения, правило находит по комментарию с именем группы |
| 7 | Неверный адрес источника после перемаршрутизации по метке | `probes/route-netns-check.sh`, этапы 2-3 (root, два тестовых netns) | Без masquerade пакеты уходят в туннель с адресом домашней сети (`c_vpn_badsrc=2`); с masquerade - адрес туннеля (`c_vpn_ok=2`) | Masquerade на интерфейсе выхода группы, IPv4 и IPv6, только для пакетов с меткой группы (ADR-0001, п. 9) |
| 8 | LAN и loopback у приложений группы | там же, этап 4 | Работают (`10.1.0.1`, `127.0.0.1`) | - |
| 9 | Утечка при `strict` и упавшем туннеле | там же, этапы 5 и 7 | Пакетов ни на одном выходе нет; после возврата маршрута трафик идёт в туннель без перезапуска приложения | ADR-0002 подтверждён, NFR-002 |
| 10 | Режим без `strict` | там же, этап 6 | При упавшем туннеле трафик уходит домашним шлюзом | ADR-0002, п. 3 подтверждён |
| 11 | IPv6 мимо группы | там же, этапы 8-9 | Без `ip -6 rule` IPv6 группы уходит домашним шлюзом; с парой `ip -6 rule` - в туннель с верным адресом | `ip rule` и `prohibit` для обоих семейств обязательны (ADR-0001, п. 10) |
| 12 | Правило после пересоздания slice | там же, этапы 10-11 | Старое правило не совпадает: трафик группы **тихо уходит домашним шлюзом, несмотря на `strict`**; после перезагрузки правила - снова в туннель | Защита от пересоздания (ADR-0001, п. 11). Сверка Go (п. 11 в): после пересоздания `в правиле 3606800, slice 3606939, устарело` (код 3), после перезагрузки `устарело false` (код 0) |
| 13 | Chromium и Electron выводят свои процессы из группы | Наблюдение за работающими приложениями без root: `systemctl --user list-units 'app-*'`, `cgroup.procs` их scope, `systemctl --user show -p Slice -p DropInPaths` | Chrome и Cyborg переносят главный процесс и потомков (`claude`, MCP) в новые `app.slice/app-<id>-<pid>.scope`; drop-in из `app-cyborg-.scope.d` к таким scope применяется (`DropInPaths`) | Обёртка `run` их не удерживает; группа задаётся drop-in по префиксу `app-<id>-` (ADR-0001, пп. 3, 12) |
| 14 | Автозапуск идёт службой, а не scope | `probes/unit-name-check.sh` (без root): служба `app-pacheck@autostart.service` с `Slice=app.slice`, как у `systemd-xdg-autostart-generator`, и drop-in `app-pacheck@.service.d` | Служба в `pacheck.slice`: drop-in перебивает `Slice=` юнита | Drop-in `app-<id>@.service.d` в наборе (ADR-0001, п. 3) |
| 15 | `-` в id приложения | там же: scope `app-gnome-org.pa\x2dcheck-4242.scope`, drop-in `app-gnome-org.pa\x2dcheck-.scope.d` | В группе | Экранирование id как в KIO и libgnome-desktop: всё, кроме букв, цифр и `:_.`, - `\xNN` |
| 16 | Схемы имён KDE 6 и GNOME | Исходники KIO (`systemdprocessrunner.cpp`, `kprocessrunner.cpp`) и libgnome-desktop (`gnome-systemd.c`), строка `app-gnome-%s-%d.scope` в установленной библиотеке | KDE 6: служба `app-<id>@<uuid>.service` со `Slice=app.slice`; GNOME: scope `app-gnome-<id>-<pid>.scope` без `Slice`; стенд pa-e2e (`probes/e2e-binding.sh`, 2026-11-22): юниты с этими именами, запущенные `systemd-run`, - в группе | Оба префикса в наборе (ADR-0001, п. 3); оболочки вживую не проверены |
| 17 | Chromium уходит из группы при запуске не из меню | `probes/unit-name-check.sh`, `probes/chrome-move-timing.sh` (без root, Chrome headless, временный профиль) | Из терминала и с любым `CHROME_DESKTOP` - всегда `app-com.google.Chrome-<pid>.scope`; уход через 146-154 мс после старта (5 запусков) | Префикс по id всех ярлыков с тем же исполняемым файлом (ADR-0001, п. 3); `run` следит за новыми юнитами без таймера (п. 13) |
| 18 | D-Bus-активация (`DBusActivatable=true`) | `probes/dbus-activation-check.sh` (без root), исходник KIO | `dbus-daemon` держит активированные им программы в `dbus.service` (`ibus-portal`, `goa-daemon`, `snap userd`); KDE 5.115 запускает Characters по `Exec=` в `app-org.gnome.Characters-<uuid>.scope`; KIO KDE 6 и GNOME активируют через шину | В первой версии не поддерживается, `apply` и интерфейс предупреждают (ADR-0001, п. 15) |

| 19 | Electron уходит из группы при запуске из терминала | `probes/electron-scope-check.sh` (без root, Electron 45, тестовое приложение с `desktopName` `patest-desk.desktop`) | `app-patest\x2ddesk-<pid>.scope` - имя из `desktopName` в `package.json`; `CHROME_DESKTOP` не влияет; уход через 129-137 мс | Как Chrome (риск 17): префикс `app-<id>-` по ярлыку приложения (ADR-0001, пп. 3, 12) |
| 20 | Менеджер пользователя пересоздаёт slice группы | `probes/user-manager-hook-check.sh` (root, временный пользователь `pa-probe`, slice с `RefuseManualStop=yes` и `WantedBy=default.target`) | Slice стартует с менеджером; `systemctl --user stop` отклонён (`Operation refused`); после перезапуска менеджера inode новый (3612939 -> 3613729). Хук `ExecStartPost=-+` (root) при старте и перезапуске: slice к его началу уже есть, `systemctl --user` из хука работает, правило загружено, сверка `устарело false` (код 0) | Правило перезагружает хук при каждом старте менеджера (ADR-0001, п. 11 б) |
| 21 | Внешний UDP туннеля WireGuard выхода получает метку группы | Стенд e2e pa-e2e (Ubuntu 24.04, systemd 255, NetworkManager 1.46, выход `pa-vpn` - WireGuard, поднятый NetworkManager ядром), `probes/e2e-stand.sh`, 2026-11-22 | Без исключения группа не отвечает (curl по таймауту), счётчик правила метки - сотни тысяч пакетов за секунды, wg0 гонит трафик в себя: петля. Исключение только по `udp sport`: после падения выхода UDP процесса группы с бывшего порта уходит основной таблицей. Исключение по peer из ядра (адрес, sport, dport): петли нет, обе отправки окна после падения выхода - отказ (`04-verification/acceptance/release-001.md`) | Исключение underlay на каждый peer до правил меток, peer из ядра (ADR-0001, п. 16) |
| 22 | Процесс в новом slice раньше загрузки правила метки | `probes/restore-check.sh` (root, временный пользователь `pa-probe`, настоящий drop-in `user@`), хук заменён падающим; стенд e2e | Флаги «группа открыта» сняты, slice группы не стартует, `ip rule` strict на месте, пакетов группы на основном пути нет, менеджер пользователя запущен; с испорченным `ExecStartPre` (без снятия флагов) проба красная | Группа закрыта до загрузки правила (ADR-0001, п. 11 г) |
| 23 | KDE 5 в режиме scope порождает процесс до scope | Стенд pa-e2e, `probes/e2e-binding.sh`: `kioclient5 exec` с `KDE_APPLICATIONS_AS_SCOPE=1` и с `KDE_APPLICATIONS_AS_SERVICE=1`, 2026-11-22 (`04-verification/acceptance/release-002.md`) | Режим scope: первый ответ оракула с обычным адресом, процесс в slice группы через ~1.5 с; при закрытой группе запуск в cgroup запускателя вне группы. Режим службы (и при обеих переменных): служба `app-<id>@<uuid>.service` в slice группы с первого пакета, при закрытой группе запуск отклонён | Файл режима службы KDE в `~/.config/environment.d/` у пользователя с привязкой (ADR-0001, п. 3) |

## Решено оператором

- **Как приложение попадает в группу** (риски 3, 4, 13-17): набор drop-in systemd по всем схемам имён юнитов
  запускателей; копия `.desktop` с обёрнутым `Exec=` отвергнута (ADR-0001, п. 3; tui.md, «Добавление ярлыка»).
- **Проверка в `run`** (риск 17): слежение за новыми юнитами, пока команда работает, без таймера (ADR-0001, п. 13).
- **Выпадение из группы видно**: страховочная сверка ищет юниты приложений групп вне их slice (ADR-0001, п. 14).
- **D-Bus-активация** (риск 18): в первой версии не поддерживается, предупреждение (ADR-0001, п. 15).
- **DNS приложений группы** (BRD, OQ-1): в первой версии - системный резолвер, запросы DNS идут мимо выхода группы.

## Открыто

- Живая проверка оболочек KDE 6, GNOME и flatpak (риск 16) и сеанса Plasma 5.27 с файлом режима службы (риск 23) - на машинах с этими средами.
