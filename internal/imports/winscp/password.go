package winscp

import (
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"
)

// WinSCP does not encrypt a password that it saves, unless there is a master password. It only makes it unreadable at first sight, and its
// makers say so themselves. Several people have described the form: hexadecimal digits, in which each byte is turned around with one fixed
// number. Then come a mark, the number of the form, the length, the number of bytes that mean nothing, these bytes, and the text: the user
// and the server, and behind them the password. Very old versions have neither the mark nor the user and the server.

const (
	turn     = 0xA3
	withName = 0xFF // the mark
)

// unscramble returns a password. account is the user and the server as one text. ok is false if the text is something else, such as a
// password for another server.
func unscramble(stored, account string) (password string, ok bool) {
	data, err := hex.DecodeString(stored)
	if err != nil || len(data) < 2 {
		return "", false
	}
	for i := range data {
		data[i] = ^(data[i] ^ turn)
	}
	if data[0] != withName {
		text, ok := textIn(data[1:], int(data[0]))
		return text, ok && text != ""
	}
	if len(data) < 4 {
		return "", false
	}
	// The length has one byte, and in newer versions two. Only the right one gives a text that begins with the account.
	if text, ok := textIn(data[3:], int(data[2])); ok && strings.HasPrefix(text, account) {
		return text[len(account):], true
	}
	if text, ok := textIn(data[4:], int(data[2])<<8|int(data[3])); ok && strings.HasPrefix(text, account) {
		return text[len(account):], true
	}
	return "", false
}

// textIn returns a text of a length from what follows that: a number of bytes to skip, and these bytes.
func textIn(data []byte, length int) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	begin := 1 + int(data[0])
	if begin+length > len(data) {
		return "", false
	}
	text := string(data[begin : begin+length])
	return text, utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl)
}
