package main

import "testing"

func TestParseChromePagesList(t *testing.T) {
	raw := `## Pages
12: 新标签页 (chrome://new-tab-page/)
20: example-org/link-hub: Link (https://github.com/example-org/link-hub)
30: 智算云 (https://console.example.com/assets?id=1) [selected]`

	pages := parseChromePagesList(raw)
	if len(pages) != 3 {
		t.Fatalf("应解析出 3 个标签页，实际 %d", len(pages))
	}
	if pages[0].ID != 12 || pages[0].Title != "新标签页" || pages[0].Selected {
		t.Fatalf("第 1 页解析异常: %+v", pages[0])
	}
	if pages[2].ID != 30 || !pages[2].Selected || pages[2].URL != "https://console.example.com/assets?id=1" {
		t.Fatalf("第 3 页解析异常: %+v", pages[2])
	}
}
