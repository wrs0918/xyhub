package xianyu

import (
	"strings"
	"testing"
)

func TestPolishBusinessOutcome(t *testing.T) {
	tests := []struct {
		name        string
		data        map[string]any
		wantOK      bool
		wantMsgPart string
	}{
		{
			name:   "empty data is ok",
			data:   map[string]any{},
			wantOK: true,
		},
		{
			name:        "explicit success false with errorMsg",
			data:        map[string]any{"success": false, "errorMsg": "x"},
			wantOK:      false,
			wantMsgPart: "x",
		},
		{
			name:        "nested result success false",
			data:        map[string]any{"result": map[string]any{"success": false, "errMsg": "nested fail"}},
			wantOK:      false,
			wantMsgPart: "nested fail",
		},
		{
			name:   "code 200 string is ok",
			data:   map[string]any{"code": "200"},
			wantOK: true,
		},
		{
			name:        "failure keyword in msg",
			data:        map[string]any{"msg": "今日已擦亮"},
			wantOK:      false,
			wantMsgPart: "今日已擦亮",
		},
		{
			name:        "result bool false",
			data:        map[string]any{"result": false, "message": "操作限制"},
			wantOK:      false,
			wantMsgPart: "操作限制",
		},
		{
			name:        "non-ok code fails",
			data:        map[string]any{"code": "4001", "message": "请到闲鱼App操作"},
			wantOK:      false,
			wantMsgPart: "请到闲鱼App操作",
		},
		{
			name:   "code 0 and success true is ok",
			data:   map[string]any{"code": 0, "success": true, "msg": "ok"},
			wantOK: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotOK, gotMsg := polishBusinessOutcome(tc.data)
			if gotOK != tc.wantOK {
				t.Fatalf("polishBusinessOutcome(%v) ok=%v, want %v (msg=%q)", tc.data, gotOK, tc.wantOK, gotMsg)
			}
			if tc.wantMsgPart != "" && !strings.Contains(gotMsg, tc.wantMsgPart) {
				t.Fatalf("polishBusinessOutcome(%v) msg=%q, want substring %q", tc.data, gotMsg, tc.wantMsgPart)
			}
		})
	}
}

func TestFriendlyPolishError(t *testing.T) {
	msg, already := friendlyPolishError([]string{"FAIL_BIZ_IDLEITEM_POLISH_AGAIN::宝贝已经擦亮过了，请刷新一下~"}, "")
	if !already || !strings.Contains(msg, "今天已经擦亮过了") {
		t.Fatalf("POLISH_AGAIN: got msg=%q already=%v", msg, already)
	}

	msg2, already2 := friendlyPolishError([]string{"RGV587_ERROR::SM::哎哟喂,被挤爆啦"}, "")
	if already2 || !strings.Contains(msg2, "滑块") {
		t.Fatalf("RGV587: got msg=%q already=%v", msg2, already2)
	}

	msg3, already3 := friendlyPolishError([]string{"FAIL_SYS_SESSION_EXPIRED::Session过期"}, "")
	if already3 || !strings.Contains(msg3, "登录已过期") {
		t.Fatalf("SESSION_EXPIRED: got msg=%q already=%v", msg3, already3)
	}

	msg4, already4 := friendlyPolishError([]string{"FAIL_BIZ_CUSTOM::商品状态不支持"}, "FAIL_BIZ_CUSTOM::商品状态不支持")
	if already4 || !strings.Contains(msg4, "FAIL_BIZ_CUSTOM::商品状态不支持") {
		t.Fatalf("unknown code: got msg=%q already=%v", msg4, already4)
	}
}
