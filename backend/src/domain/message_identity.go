package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type MessageIdentityError struct{ Code, Reason string }

func (e *MessageIdentityError) Error() string { return e.Code + ": " + e.Reason }

func ValidateClientMessageID(id string) error {
	if id == "" || strings.TrimSpace(id) == "" {
		return &MessageIdentityError{Code: "client_message_id_required", Reason: "必须提供客户端持久化的 client_message_id；同一消息重试沿用原编号，不能在服务端补新编号"}
	}
	if !utf8.ValidString(id) || utf8.RuneCountInString(id) > 128 || strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return &MessageIdentityError{Code: "invalid_client_message_id", Reason: "client_message_id 须为1..128字符，不能含空白或控制字符"}
	}
	return nil
}
