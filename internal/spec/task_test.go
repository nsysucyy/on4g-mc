package spec

import (
	"strings"
	"testing"
	"time"
)

func TestTasksValidate(t *testing.T) {
	ok := []Task{{At: 0, Days: 127, Do: "restart"}, {At: 1439, Days: 1, Do: "say", Text: "晚安 <3"}, {At: 300, Days: 62, Do: "command", Text: "/time set day"}}
	if err := ValidateTasks(ok); err != nil {
		t.Error(err)
	}
	if err := ValidateTasks(nil); err != nil {
		t.Error("可以全部拿掉", err)
	}
	for _, x := range []Task{{At: -1, Days: 1, Do: "restart"}, {At: 1440, Days: 1, Do: "restart"}, {Days: 0, Do: "restart"}, {Days: 128, Do: "restart"}, {Days: -1, Do: "restart"},
		{Days: 1, Do: "stop"}, {Days: 1}, {Days: 1, Do: "say"}, {Days: 1, Do: "say", Text: "  "}, {Days: 1, Do: "command", Text: " / "}, {Days: 1, Do: "restart", Text: "x"},
		{Days: 1, Do: "say", Text: "a\nop x"}, {Days: 1, Do: "command", Text: "a\x00"}, {Days: 1, Do: "say", Text: strings.Repeat("哈", 201)}} {
		if ValidateTasks([]Task{x}) == nil {
			t.Errorf("不能收：%+v", x)
		}
	}
	if ValidateTasks([]Task{ok[0], ok[0]}) == nil {
		t.Error("一模一樣的不用兩個")
	}
	many := []Task{}
	for i := range 11 {
		many = append(many, Task{At: i, Days: 1, Do: "restart"})
	}
	if ValidateTasks(many) == nil || ValidateTasks(many[:10]) != nil {
		t.Error("最多 10 個")
	}
}

func TestTaskNext(t *testing.T) {
	at := func(s string) time.Time {
		x, err := time.ParseInLocation("2006-01-02 15:04:05", s, Taipei)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	for _, x := range []struct {
		now        string
		days, mins int
		want       string
	}{
		{"2026-12-25 04:00:00", 127, 300, "2026-12-25 05:00:00"}, // 星期五
		{"2026-12-25 05:00:00", 127, 300, "2026-12-26 05:00:00"}, // 剛好是現在：算做過了
		{"2026-12-25 06:00:00", 1 << 5, 300, "2027-01-01 05:00:00"},
		{"2026-12-25 06:00:00", 1<<0 | 1<<1, 0, "2026-12-27 00:00:00"},
		{"2026-12-31 23:59:59", 127, 0, "2027-01-01 00:00:00"},
	} {
		// 主機的時區不一樣也不能差
		if got := (Task{At: x.mins, Days: x.days}).Next(at(x.now).UTC()); !got.Equal(at(x.want)) {
			t.Errorf("%+v 得到 %v", x, got.In(Taipei))
		}
	}
}
