package main

import "testing"

func TestMessageWindow(t *testing.T) {
	msgs := []HubMessage{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	last, more, ok := messageWindow(msgs, "", 2)
	if !ok || !more || len(last) != 2 || last[0].ID != "c" {
		t.Fatal("对话尾页不正确")
	}
	msgs = append(msgs, HubMessage{ID: "e"})
	first, more, ok := messageWindow(msgs, last[0].ID, 2)
	if !ok || more || len(first) != 2 || first[0].ID != "a" || first[1].ID != "b" {
		t.Fatal("追加消息后向前翻页重复或遗漏")
	}
	if _, _, ok := messageWindow(msgs, "missing", 2); ok {
		t.Fatal("不能用最新消息替代已失效的历史锚点")
	}
	if all, more, ok := messageWindow(msgs, "", 0); !ok || more || len(all) != len(msgs) {
		t.Fatal("未指定分页参数时应保留原接口语义")
	}
}
