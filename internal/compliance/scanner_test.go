package compliance

import (
	"testing"
)

func TestScanContent_CleanPass(t *testing.T) {
	res := ScanContent("AI智能效率工具 独享体验方案 30天", "拍下后站内私信交付，全程闲鱼平台担保，质保说明见详情。")
	if res.Verdict != VerdictPass || !res.Passed || res.Score != 100 || len(res.Hits) != 0 {
		t.Fatalf("expected clean pass, got %+v", res)
	}
}

func TestScanContent_AllFourBuckets(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		desc        string
		wantBucket  string
		wantVerdict string
		wantPassed  bool
	}{
		{
			name:        "redline VPN",
			title:       "高速稳定VPN翻墙节点",
			desc:        "不限流量",
			wantBucket:  BucketRedline,
			wantVerdict: VerdictBlock,
			wantPassed:  false,
		},
		{
			name:        "traffic diversion",
			title:       "数字权益服务",
			desc:        "请加V联系或扫码拍另一个链接发你",
			wantBucket:  BucketTrafficDiversion,
			wantVerdict: VerdictBlock,
			wantPassed:  false,
		},
		{
			name:        "exaggeration",
			title:       "永久不掉 成品号 自动发货",
			desc:        "提供邮箱密码和2FA，绝对稳定",
			wantBucket:  BucketExaggeration,
			wantVerdict: VerdictWarn,
			wantPassed:  true,
		},
		{
			name:        "ai search blocked case-insensitive",
			title:       "chatgpt Plus 会员代办",
			desc:        "支持 claude 与 grammarly 体验",
			wantBucket:  BucketAISearchBlocked,
			wantVerdict: VerdictWarn,
			wantPassed:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := ScanContent(tc.title, tc.desc)
			if res.Verdict != tc.wantVerdict {
				t.Fatalf("verdict=%s, want %s (hits=%+v)", res.Verdict, tc.wantVerdict, res.Hits)
			}
			if res.Passed != tc.wantPassed {
				t.Fatalf("passed=%v, want %v", res.Passed, tc.wantPassed)
			}
			foundBucket := false
			for _, h := range res.Hits {
				if h.Category == tc.wantBucket {
					foundBucket = true
				}
				if h.Suggestion == "" {
					t.Errorf("hit %q missing suggestion", h.Term)
				}
				if h.MatchedText == "" {
					t.Errorf("hit %q missing matched_text", h.Term)
				}
			}
			if !foundBucket {
				t.Fatalf("expected bucket %s in hits: %+v", tc.wantBucket, res.Hits)
			}
			if res.Score >= 100 {
				t.Fatalf("expected score penalty, got %d", res.Score)
			}
		})
	}
}

func TestScanContent_ToDTO(t *testing.T) {
	res := ScanContent("Grok 会员", "官方直充")
	dto := res.ToDTO()
	if dto.Score != res.Score || len(dto.Hits) != len(res.Hits) || dto.Passed != res.Passed {
		t.Fatalf("DTO mismatch: %+v vs %+v", dto, res)
	}
}
