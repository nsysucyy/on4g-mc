package spec

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

var seedRe = regexp.MustCompile(`^-?[0-9]{1,19}$`)

// Seed 把使用者填的地圖種子換成數字，跟遊戲自己換的一樣（數字照用，其他的當成文字算雜湊），所以地圖不會變。
// 主機和安裝程式只會看到數字，不用擔心奇怪的字。
func Seed(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	if utf8.RuneCountInString(text) > 100 {
		return "", Say("地圖種子最多 100 個字")
	}
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return strconv.FormatInt(n, 10), nil
	}
	var h int32 // Java 的 String.hashCode
	for _, c := range utf16.Encode([]rune(text)) {
		h = h*31 + int32(c)
	}
	return strconv.Itoa(int(h)), nil
}
