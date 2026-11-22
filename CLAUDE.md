<!-- >>> dex-auto: flow -->
## Порядок работы

Разработка идёт циклом **Требования -> Разработка -> Фиксация истины**: каждый шаг - трек dex-auto, шаг не начат, пока
не сдан предыдущий. Истина проекта - корпус по `.docs_layout`: единица `approved` обязывает, `review` - черновик до
приёмки человеком; принятое становится требованием следующих задач. Цель параллельно другой - свой worktree и сессия
в нём: журнал цели привязан к каталогу сессии.

## Сборка и гейты

- Сборка: `CGO_ENABLED=0 go build -trimpath -o bin/ ./cmd/...` — статические бинарники (ADR-0004); Go 1.27, `GOTOOLCHAIN=local`
- Пакет deb: `sh packaging/deb/build.sh [версия] [amd64|arm64]` → `dist/`; версия — файл `VERSION`
- Проверка типов и статический анализ: `go vet ./...`
- Линтер и формат: `go tool golangci-lint run` (`.golangci.yml`, версия в `go.mod`)
- Тесты: `go test -race ./...`; root-проверки — `docs/04-verification/probes/`
- Аудит зависимостей: `go tool govulncheck ./...`
- Прогон в CI: `.github/workflows/ci.yml` — все гейты на push и PR

## Карта

- `.cyborg/passport/` — Паспорт продукта «Зачем и для кого» — источник, из которого перенесены BRD и ADR корпуса
- `docs/` — Корпус документации: BRD продукта, ADR, счётчики номеров; пути по ключам .docs_layout
- `cmd/pa/` — команда утилиты (без аргументов - интерфейс, `version`, `run`, `apply`, `apply --from-stdin --expect`, `uninstall`); `cmd/pa-nftprobe/` — живая проверка правил nftables (root); `cmd/pa-applyprobe/` — `apply` с выходами из аргументов для пробы `docs/04-verification/probes/apply-check.sh` (root)
- `packaging/deb/` — пакет deb: build.sh, postinst/prerm/postrm, README.Debian (packaging.md)
- `internal/apply/` — `pa apply` и `pa uninstall`: фазы приведения системы к конфигу и порядок без утечки (config.md, ADR-0001..0003)
- `internal/tui/` — интерфейс `pa` без аргументов (Bubble Tea, ADR-0005): экраны, мастер, запуск одного `sudo pa apply --from-stdin`; систему не меняет
- `internal/draft/` — черновик правок конфига поверх файла, построчная запись с сохранением чужих групп, отчёт «что изменится»
- `internal/config/` — разбор и проверка `/etc/per-app-routing/config.yaml`; формат — `docs/03-architecture/design/config.md`
- `internal/state/` — выбор и хранение таблиц, меток и приоритетов групп (`/var/lib/per-app-routing`)
- `internal/route/` — таблица группы по намерению и `ip rule` через netlink
- `internal/nm/` — активное соединение NetworkManager и его устройство по D-Bus (только чтение)
- `internal/userunit/` — юнит slice группы и менеджер systemd пользователя
- `internal/nftmark/` — правило метки slice группы в nftables и его сверка со slice (ADR-0001, пп. 4, 11)
- `internal/nfttable/` — чтение правил и снятие таблицы inet по имени, общие для nftmark и nftmasq
- `internal/nftmasq/` — masquerade пакетов группы по метке (ADR-0001, п. 9)
- `internal/wgdev/` — порт и адреса peer устройства WireGuard ядра по generic netlink (исключение underlay)
- `internal/appbind/` — привязка приложений к группе: каталоги drop-in менеджера пользователя, поле `prefixes`, желаемый набор группы, id приложения по схеме имени юнита запускателя
- `internal/desktop/` — чтение ярлыков .desktop и приложения с общим исполняемым файлом
- `internal/dropout/` — поиск выпавших из группы приложений и память сообщённого (ADR-0001, п. 14)
- `internal/grouprun/` — `pa run`: запуск команды в slice группы и слежение за уходом её процессов в чужой юнит (run.md, ADR-0001, п. 13)
- `internal/hooks/` — хуки восстановления: drop-in user@, dispatcher NetworkManager, сервис и таймер сверки (ADR-0003)
- `internal/marker/`, `internal/atomicfile/`, `internal/safefs/` — метка файлов утилиты, атомарная запись, чтение root-ом в каталогах пользователя
- `internal/netnstest/` — перезапуск теста в своём user+net namespace; `PA_REQUIRE_NETNS=1` превращает пропуск в падение

## Правила

Свода правил нет: ревью судит по практике стека; свод из истории ревью MR собирает `/dex-rulebook-miner:rulebook`

## Запреты

Запретов нет.
<!-- <<< dex-auto: flow -->
