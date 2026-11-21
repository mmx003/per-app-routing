// Package nfttable - общие для таблиц nft утилиты операции: чтение правил цепочки и снятие таблицы inet по имени; отсутствие таблицы - не ошибка.
package nfttable

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"

	"github.com/google/nftables"
)

// Missing сообщает, что ошибка ядра означает отсутствие таблицы или цепочки.
func Missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT)
}

// Rules читает правила цепочки chain таблицы inet table; таблицы или цепочки нет - пусто.
func Rules(c *nftables.Conn, table, chain string) ([]*nftables.Rule, error) {
	t := &nftables.Table{Family: nftables.TableFamilyINet, Name: table}
	rules, err := c.GetRules(t, &nftables.Chain{Name: chain, Table: t})
	if err != nil && !Missing(err) {
		return nil, fmt.Errorf("правила таблицы %s: %w", table, err)
	}
	return rules, nil
}

// Drop удаляет таблицу inet table целиком; таблицы нет - не ошибка.
func Drop(c *nftables.Conn, table string) error {
	c.DelTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: table})
	if err := c.Flush(); err != nil && !Missing(err) {
		return fmt.Errorf("удаление таблицы %s: %w", table, err)
	}
	return nil
}
