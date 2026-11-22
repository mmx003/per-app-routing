---
status: review
date: 2026-11-22
relates_to: BR-007, ADR-0004, ADR-0005
---

# Протокол приёмки. Релиз 005: интерфейс `pa`

Цель: `pa` без аргументов от обычного пользователя в терминале открывает полноэкранный интерфейс: таблица групп пользователя, мастер создания группы, правка выхода, локальной сети, режима, ярлыков и префиксов выпавших приложений, удаление; правки копятся в черновике, перед применением показывается, что изменится, применение - один `sudo pa apply --from-stdin --expect <sha256|none>`. Устройство и порядок отказов - `docs/03-architecture/design/tui.md`; выбор библиотеки - ADR-0005.

**Статус: сквозной сценарий интерфейса на стенде VM 230 пройден на бинарнике итогового коммита fa1874b (53 проверки «ok», расхождений 0); прежние пробы `e2e-run.sh` (87) и `e2e-dropout.sh` (39) на том же бинарнике - расхождений 0 (код `dropout.Procs` и `SearchUser` общий у `pa run`, `pa apply` и интерфейса); полный набор гейтов на машине разработчика зелёный.** Протокол фиксирует только то, что прогнано.

## Бинарник

Собран `CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -o bin/ ./cmd/...` из чистого дерева на коммите `fa1874bc7bc06c59ffaaaf6efdf7310591b6dd49` - он включает правки по ревью и пропуск недоступного профиля NetworkManager (раздел «Правки после ревью»); после него меняются только документы. Первый прогон стенда шёл на 7ea2904 (sha256 `461548b23bc4ec9d…`) и тоже дал 53 «ok», итог протокола - по прогону на fa1874b. `ldd bin/pa` отвечает «не является динамическим исполняемым файлом» (локаль русская; «not a dynamic executable»).

| Бинарник | sha256 | Сверка на стенде |
|---|---|---|
| `bin/pa` (fa1874b) | 8327644431d8ec047bb5aa213408ad58350dbd8d9f71849a4f74cea4ba785442 | каждая проба: `sha256sum /usr/local/bin/pa` на VM 230 равен локальному (проверка «ok»); `e2e-tui.sh` - `8327644431d8ec04` |

Стенд откатывался `qm rollback 230 clean` до и после каждого прогона (`rollback` из `e2e-lib.sh`).

## Гейты (машина разработчика)

Гейты прогнаны на fa1874b, полным набором.

В команде тестов нет `CGO_ENABLED=0` намеренно: `-race` требует cgo (`CGO_ENABLED=0 go test -race` отвечает «go: -race requires cgo; enable cgo by setting CGO_ENABLED=1»), поэтому тесты идут с cgo по умолчанию, а `CGO_ENABLED=0` стоит только у сборки поставляемого бинарника (ADR-0004, п. 2).

| Гейт | Команда | Исход |
|---|---|---|
| Сборка | `CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -o bin/ ./cmd/...` | exit 0 |
| Статический бинарник | `ldd bin/pa` | не динамический |
| Статический анализ | `go vet ./...` | exit 0 |
| Формат | `gofmt -l .` | пусто |
| Линтер | `go tool golangci-lint run` | 0 issues |
| Тесты, с гонками | `PA_REQUIRE_NETNS=1 go test -race -count=1 ./...` | 23 пакета с тестами ok (`cmd/pa-nftprobe` без тестов), exit 0 |
| Покрытие операторов | `go test -cover` тех же пакетов (после правок по ревью измерены `internal/draft`, `internal/tui`, `internal/apply`, `internal/config`, `internal/nm`) | `internal/draft` 90.9%, `internal/tui` 84.0%, `cmd/pa` 69.3%, `internal/apply` 89.3% (`FromStdin` 100%, `fromStdin` 85.0%, `writeConfig` 100%), `internal/appbind` 98.1%, `internal/config` 90.9%, `internal/dropout` 97.8%, `internal/desktop` 94.4%, `internal/grouprun` 92.7%, `internal/userunit` 69.4%, `internal/nm` 70.3% |
| Зависимости | `go tool govulncheck ./...` | No vulnerabilities found |

Не покрыты тестами и исполняются только сквозным прогоном: живые обёртки `tui.Live` (чтение конфига, NetworkManager, поиск ярлыков, менеджер systemd пользователя), `isTerminal` и живой `ui` в `cmd/pa`; отказы `Mkdir`, `os.Chmod` каталога конфига и записи файла в `writeConfig` закреплены тестами (`TestFromStdinConfigWriteFailure*`, `TestFromStdinChmodOfNewConfigDirFailureIsCode1AndSkipsApply`). CI не гонялся: push запрещён.

## Правки после ревью

Правки поверх a067508 по находкам ревью; сквозной прогон стенда повторён на fa1874b после всех правок.

- Малое окно: вопрос о выходе и удалении виден и отвечается в кадре «Увеличьте окно» (`model.frame`, `handleKey`).
- Применение: SIGTERM и SIGHUP во время sudo снимают ожидание Enter, код убитого сигналом sudo - 128+N (`sudo.go`).
- Списки выходов: курсор зажимается, когда профили NetworkManager обновились и список стал короче; кадр не падает при курсоре за концом любого экрана (`clampCur`, `compose`).
- Сумма для `--expect` - одна функция `config.Sum` (и `config.NoFile`, `config.ValidExpect`) для `draft.Expect`, `tui.applied`, `apply.fromStdin` и разбора флага.
- Сообщение после применения при коде не 0 и файле, равном черновику, не утверждает «применено».
- Поиск ярлыков на экране группы набирает пробел; в мастере пробел отмечает ярлык - строка на шаге говорит, что поиск идёт одним словом.
- `draft.Render`: комментарии строка в строку над ключом с отступом не глубже ключа уходят с удалённой группой, комментарий глубже ключа (поле предыдущей группы) остаётся; хвостовой комментарий строки `groups:` сохраняется.
- `config.ReadFile`: отказ на любом шаге чтения несёт причину для `errors.Is`.
- Профиль NetworkManager, закрытый для пользователя по `connection.permissions` или удалённый между `ListConnections` и `GetSettings`, пропускается, остальные профили видны в мастере (`nm.profiles`, `hiddenProfile`). До правки один такой профиль превращал весь список в ошибку: шапка писала «NetworkManager не отвечает», группу было не создать. Имена ошибок сняты на стенде: от `pauser` `GetSettings` профиля с `connection.permissions user:root` отвечает `org.freedesktop.NetworkManager.Settings.PermissionDenied`, несуществующий путь - `org.freedesktop.DBus.Error.UnknownMethod`. Живая проверка на стенде с таким профилем: шапка перечисляет остальные профили, шаг «выход» мастера предлагает их же. Тест `TestProfilesErrorsAreWholeSnapshotErrorsExceptHiddenProfile` показан красным порчей (пропуск отключён), прочие отказы по-прежнему дают ошибку целиком.
- Тесты: `review_fixes_test.go` (tui), `TestRenderDeleted*` (в том числе `TestRenderDeletedGroupKeepsIndentedFieldCommentOfThePreviousGroup`), `TestRenderEdited*` (draft), `TestFromStdinConfigWriteFailure*`, `TestFromStdinChmodOfNewConfigDirFailureIsCode1AndSkipsApply` (apply), `TestProfilesErrorsAreWholeSnapshotErrorsExceptHiddenProfile` (nm), `sum_test.go` (config).

## Что закреплено тестами (без терминала и root)

| Требование | Где |
|---|---|
| `pa` без аргументов: root получает отказ с текстом про sudo раньше проверки терминала, без терминала - справка, код 2 в обоих случаях; формы `apply --from-stdin --expect` (none или 64 hex, любой регистр), неверные формы - справка и код 2 без чтения stdin | `cmd/pa`: `TestUIGateRefusesRootBeforeTerminalAndNonTerminalWithUsage`, `TestRunWithoutArgumentsOpensInterface`, `TestRunApplyFromStdinPassesExpectAndCode`, `TestRunUnknownCommandPrintsUsageWithAllCommands` |
| `apply --from-stdin`: разбор до блокировки, сверка sha256 под блокировкой состояния, атомарная запись 0644, код 3 при чужой правке и при неверном конфиге, файл остаётся при любом коде apply | `internal/apply/stdin_test.go` |
| Черновик: чужие группы и комментарии сохраняются построчно, `config.Parse(Render())` равен правкам; своя группа по uid, затем по логину; имена (занятое, чужое, освобождённое удалением); состояния «применено», «изменено», «применено частично»; перенос правок на новый файл | `internal/draft`: `TestRender*`, `TestNameFreeTable`, `TestOpenSplitsOwn`, `TestStateChangedPartialApplied`, `TestPutEqualToFile`, `TestRebaseKeepsOwn`, `TestChanges*` |
| Экраны: минимальное окно 80x24 и «загрузка», подсказки клавиш в последней строке каждого экрана, только свои группы, столбцы и состояния, «приложение удалено», шапка NetworkManager и недоступность выбора выхода без него, мастер (шаги, Esc, Shift+Tab, имена, выход, ярлыки, сводка), поиск ярлыков, экран группы (локальная сеть, режим, выход, ярлыки, процессы из `/sys/fs/cgroup` и `/proc`), предупреждения, выпавшие приложения и добавление префикса, удаление с подтверждением | `internal/tui/screens_test.go` |
| «Что изменится»: добавленные, удалённые, изменённые группы с полями, следствия (nft, drop-in, хуки), пустая дельта со строкой о сверке, применение разрешено и при пустой дельте | `TestChangesScreenShowsDeltaEffectsAndEmptyCase`, `TestApplyRefusesWhenBinaryReplacedAndEmptyDeltaStillAllowsApply` |
| Один sudo: argv `/usr/bin/sudo <pa> apply --from-stdin --expect <sha|none>`, черновик на stdin; заменённый бинарник - отказ до запуска; исход судится по файлу: равен отправленному, изменён чужим, не записан (коды 1, 3, прочие), sudo не запустился | `TestApplyBuildsOneSudoCommandWithDraftOnStdinAndExpect`, `TestApplied*`, `internal/tui/app_test.go`: `TestApplyExec*`, `TestSameAsRunningComparesInodeOfExecutable` |
| Выход: подтверждение только при грязном черновике; SIGTERM и SIGHUP - код 128+N и пересылка работающему sudo, SIGINT при работающем sudo игнорируется | `TestQuitAsksOnlyWithDirtyDraft`, `TestSignals*`, `TestSignalTermIsForwardedToRunningSudo` |
| Старт: чтение конфига (нет файла - пустой черновик; нет прав - код 3 и подсказка про 0644 через настоящий `config.ReadFile`; ошибка разбора - код 3 с местом) | `TestLoadDraft*`, `config.TestReadFileUnreadableKeepsPermissionCause` |
| Границы: `internal/tui` и `internal/draft` не тянут nftables, netlink и фазы apply; библиотека терминала - только в `internal/tui` и `cmd/pa`; `os/exec` в продуктовом коде - только `grouprun/run.go` и `tui/sudo.go` | `internal/tui/isolation_test.go`, `apply.TestProductCodeDoesNotSpawnProcesses` |
| Общие механизмы после сведения: `dropout.Procs`, `SearchUser`, `userunit.RunningOutside`, `appbind.Plan.Warnings`, `nm.Live.Profiles`, поля ярлыка `Name`, `Type`, `NoDisplay` | тесты своих пакетов; прежние тесты `apply` и `grouprun` зелёные |

Новые тесты правок по ревью показаны красными на a067508 (копия дерева без правок): вопрос о выходе в малом окне, ожидание Enter после SIGTERM и SIGHUP, паника кадра при сокращении списка выходов (`slice bounds out of range`), поиск фразы с пробелом, сообщение «применено» при коде 1, комментарии при удалении группы; запись конфига - порчей (`return CodeOK` вместо `CodePartial` у `Mkdir` и `atomicfile.Write`). Ранее красным показаны порчей целевой ветки (каждая порча откатывалась, тест краснел по своей причине): порог высоты окна снят; выход без вопроса при грязном черновике; исход не судится по файлу; чужая правка не переносит черновик; sudo при заменённом бинарнике; в argv вместо хеша `none`; SIGINT уходит в интерфейс при работающем sudo; код сигнала не 128+N; SIGTERM не пересылается; нет подсказки про права; сверка бинарника без inode; ненулевой код apply как ошибка запуска; скрытые ярлыки в списке; неоднозначный профиль не помечен; удаление без предупреждения и без `Delete`; root без терминала получает справку; короткий `--expect` принят; `--expect` без `--from-stdin` принят; отвергнутые префиксы без предупреждения; в `tui` добавлен импорт `route`, в `config` - `bubbletea`.

## Сквозной сценарий на VM 230: `e2e-tui.sh`

Запуск: `bash docs/04-verification/probes/e2e-tui.sh bin/pa` из чистого дерева на fa1874b (`e2e-lib.sh`; стенд VM 230, пользователь `pauser`, выход `pa-vpn` (WireGuard, 10.99.0.2), оракул на VM 231 отдаёт адрес источника). Интерфейс работает в tmux под `pauser` (окно 120x40, `TERM=xterm-256color`) и управляется нажатиями клавиш; применение идёт настоящим sudo по правилу `/etc/sudoers.d/pa-tui-probe` без пароля, которое разрешает `pauser` только `/usr/local/bin/pa apply --from-stdin *` и исчезает при откате. Итог по фактическому выводу (прогон 2026-11-22T09:28Z): **53 проверки «ok», расхождений 0, «ИТОГ: все проверки пройдены»**.

| Шаг | Что подтверждено |
|---|---|
| 0 | Откат `clean`, установка `bin/pa` (sha256 равен локальному), ярлык `paapp`, правило sudoers проверено `visudo -cf` |
| 1 | `pa` от root - код 2 и «запускайте без sudo: права запросятся при применении»; `pa` без терминала - код 2 и справка; конфиг 0600 - код 3 и подсказка `sudo chmod 644 …` |
| 2 | Главный экран без файла: «групп нет», шапка с пользователем и соединениями NM, подсказки клавиш в последней строке; окно 70x20 - «Увеличьте окно: нужно не меньше 80×24, сейчас 70×20», возврат окна - прежний экран |
| 3 | Мастер: имя `vpn`, выход `pa-vpn`, без локальной сети, режим по умолчанию, ярлык `paapp`; сводка; до применения файла конфига нет; применение - **один** запуск sudo (журнал), файл `root:root 0644` с группой, выходом, `lan: false`, `paapp`; drop-in привязки записан; slice запущен; контроль: `curl` вне группы - 192.168.1.15; `pa run vpn -- curl` - **адрес выхода 10.99.0.2** |
| 4 | Смена режима тем же путём: в файле `strict: false`, выход по-прежнему `pa-vpn` |
| 5 | Удаление группы: подтверждение, до применения группа в файле остаётся, после - `groups: {}`, `ip rule` группы и drop-in сняты |
| 6 | Чужая правка файла между чтением и применением: apply завершается кодом 3 («конфиг изменён после чтения, откройте интерфейс заново»), чужая строка в файле на месте, правка интерфейса не записана, интерфейс переносит черновик на новый файл; sudo запущен один раз |
| 7 | `pa apply --from-stdin` без интерфейса: `--expect none` при существующем файле и чужой хеш - 3; неверный конфиг на stdin - 3 и файл не тронут; неверный `--expect` и `--expect` без `--from-stdin` - 2; верный хеш и тот же конфиг - 0 |

Находки прогонов на стенде:

- Конфиг 0600 (так его пишут прежние пробы): интерфейс печатал одну строку без подсказки про права 0644. Причина: `config.Error` не хранил исходную ошибку, `errors.Is(err, fs.ErrPermission)` был ложен, а тест подставлял голый `PathError` и был зелёным на дефекте. Исправлено в механизме: `config.Error` получил `Err` и `Unwrap`, тест идёт через настоящий `config.ReadFile`; красным показан порчей (`Err` не заполняется). Шаг 1 пробы закрепляет исправление.
- Первые прогоны пробы дали расхождения самой пробы, не продукта: вывод прежнего apply остаётся в истории окна tmux, и подсчёт строк «apply завершился с кодом» шёл по окну, а не по приросту истории; поправлено (`screen_all`, `wait_more`).

## Прежние пробы на том же бинарнике

`e2e-run.sh` (`pa run`, слежение за уходом процессов): 87 проверок «ok», расхождений 0. `e2e-dropout.sh` (выпавшие приложения в `pa apply`): 39 проверок «ok», расхождений 0. Оба прогона нужны потому, что поиск процессов и выпавших приложений сведён в `dropout.Procs` и `SearchUser` и вызывается из `grouprun`, `apply` и интерфейса.

## Не проверено

- Запрос пароля sudo из интерфейса: проба идёт с правилом без пароля; sudo читает пароль с терминала, а не со stdin (там черновик), но запрос с паролем на стенде не прогонялся.
- Терминалы кроме tmux с `xterm-256color`; оболочки GNOME и KDE на стенде нет, ярлыки с `DBusActivatable` проверены тестами на подставных данных.
- CI (push запрещён).
- Пересборка под arm64 не делалась (ADR-0004, п. 2 - только amd64 проверено).
