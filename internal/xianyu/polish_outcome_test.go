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
