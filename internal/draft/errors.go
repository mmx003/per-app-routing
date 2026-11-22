package draft

import "errors"

var (
	errForeignName = errors.New("имя занято группой другого пользователя")
	errTakenName   = errors.New("имя занято: такая группа уже есть")
)
