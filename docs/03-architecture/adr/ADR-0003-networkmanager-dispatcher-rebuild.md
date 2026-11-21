---
id: ADR-0003
status: review
date: 2026-11-21
relates_to: product, BR-004, BR-006
origin: derived
reconstructed_from:
  - POSTANOVKA.md
  - .cyborg/passport/why.md
---

# ADR-0003 Платформа - десктоп с NetworkManager, таблицы групп пересобирает хук dispatcher.d

> Реконструировано из документов проекта, не согласовано. Кода в репозитории нет: раздел
> «Решение» - норма без состояния кода.

Метки источника пункта: **[док]** - решение записано в документе проекта; **[замер]** - проверено
на машине автора и записано в паспорте; **[вывод]** - инженерный вывод, нуждается в подтверждении.

## Decision Drivers

- таблица группы - копия маршрутов основной таблицы и устаревает при смене сети и реконнекте VPN (POSTANOVKA.md:55, BR-006);
- самый простой путь для первой версии (why.md:19);
- приложения с ярлыками живут на десктопе, где NetworkManager есть по умолчанию (why.md:19).

## Context

На машине автора `vpn0` создаёт `openconnect`, запущенный плагином NetworkManager
(`nm-openconnect-service`, соединение типа `org.freedesktop.NetworkManager.openconnect`), а не
демон Cisco `vpnagentd`: подъём и падение VPN проходят через NetworkManager (why.md:51).

## Decision

1. **[док]** Таблица группы собирается копированием выбранных маршрутов основной таблицы (POSTANOVKA.md:53).
   Проверка: каждый маршрут таблицы группы присутствует в основной таблице на момент сборки.
2. **[док]** Таблицы групп пересобирает хук NetworkManager в `dispatcher.d` при смене сети и
   реконнекте VPN (POSTANOVKA.md:55, why.md:19).
   Проверка: после `nmcli connection down` и `up` выхода таблица группы снова содержит выбранные маршруты.
3. **[док]** Первая версия поддерживает Ubuntu Desktop и совместимые дистрибутивы с NetworkManager и
   выходы, которыми управляет NetworkManager (why.md:19, why.md:51).
   Проверка: выход, назначаемый таблице группы, перечислен в `nmcli connection show --active`.

## Consequences

- Positive: один механизм событий на все поддерживаемые выходы; отдельный хук под AnyConnect не нужен (why.md:51).
- Negative: системы на netplan + systemd-networkd и VPN-клиенты в обход NetworkManager не поддерживаются.
- Risks: выход, поднятый в обход NetworkManager, не вызывает пересборку - таблица устаревает молча
  до ближайшего события NetworkManager.

## Alternatives Considered

- **Ubuntu Server: netplan + systemd-networkd.** Вне первой версии (why.md:19).
- **Отдельный хук под клиент Cisco `vpnagentd`.** Снят: на машине автора `vpn0` поднимается через
  NetworkManager (POSTANOVKA.md:65, why.md:51).
- **VPN-клиенты в обход NetworkManager (собственный демон, `wg-quick`).** Вне рамок первой версии (why.md:51).

## Links

- ADR-0001 - группа и метка, к которой привязана таблица.
