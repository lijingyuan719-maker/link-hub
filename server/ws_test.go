package main

import "testing"

// 验证全量消息与 lite 裁剪副本计算出的末尾内容签名完全一致，避免心跳误判触发全量重绘
func TestCalcLastMessageSignatureMatchesLiteCompact(t *testing.T) {
	msgs := []HubMessage{
		{ID: "u1", Role: "user", Text: "帮我查一下"},
		{
			ID:   "a1",
			Role: "assistant",
			Parts: []HubPart{
				{
					Type:     "tool",
					ToolName: "run_command",
					Status:   "completed",
					Input:    map[string]any{"CommandLine": "ls -la /tmp"},
					Output:   "一大段工具原始输出，在 lite 模式中会被置空裁剪，绝不能影响前后端签名一致性",
				},
				{
					Type: "text",
					Text: "| 列1 | 列2 | 列3 |\n| --- | --- | --- |\n| 内容A | 内容B | 内容C |",
				},
			},
		},
	}

	fullID, fullSig := calcLastMessageSignature(msgs)
	liteID, liteSig := calcLastMessageSignature(compactMessagesForLite(msgs))

	if fullID != liteID || fullID != "a1" {
		t.Fatalf("末尾消息 ID 不一致: full=%q lite=%q", fullID, liteID)
	}
	if fullSig != liteSig {
		t.Fatalf("全量与 lite 签名不一致导致前端周期重刷: full=%d lite=%d", fullSig, liteSig)
	}
}
