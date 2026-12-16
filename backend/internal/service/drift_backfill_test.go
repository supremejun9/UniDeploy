package service

import (
	"strings"
	"testing"
)

func TestUnifiedLineDiff(t *testing.T) {
	cases := []struct {
		name    string
		oldText string
		newText string
		want    []string // 期望按顺序出现的行（- / + / 空格 前缀）
	}{
		{
			name:    "无差异返回空",
			oldText: "a: 1\nb: 2\n",
			newText: "a: 1\nb: 2\n",
			want:    nil,
		},
		{
			name:    "单行修改",
			oldText: "tag: release_20261119-2\n",
			newText: "tag: RC_1203-5\n",
			want:    []string{"- tag: release_20261119-2", "+ tag: RC_1203-5"},
		},
		{
			name:    "前后文保留",
			oldText: "app:\n  name: demo\nreplicas: 2\nprobe: info\n",
			newText: "app:\n  name: demo\nreplicas: 3\nprobe: info\n",
			want:    []string{"app:", "  name: demo", "- replicas: 2", "+ replicas: 3", "probe: info"},
		},
		{
			name:    "新增行",
			oldText: "a: 1\n",
			newText: "a: 1\nb: 2\n",
			want:    []string{"a: 1", "+ b: 2"},
		},
		{
			name:    "超长上下文折叠",
			oldText: strings.Repeat("same: x\n", 20) + "replicas: 2\n" + strings.Repeat("tail: y\n", 20),
			newText: strings.Repeat("same: x\n", 20) + "replicas: 3\n" + strings.Repeat("tail: y\n", 20),
			want: []string{
				"same: x", "same: x", "same: x", "…",
				"same: x", "same: x", "same: x",
				"- replicas: 2", "+ replicas: 3",
				"tail: y", "tail: y", "tail: y", "…",
				"tail: y", "tail: y", "tail: y",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := unifiedLineDiff(tc.oldText, tc.newText)
			if tc.want == nil {
				if got != "" {
					t.Fatalf("期望空 diff，得到: %q", got)
				}
				return
			}
			lines := strings.Split(got, "\n")
			if len(lines) != len(tc.want) {
				t.Fatalf("diff 行数不符\n期望: %v\n实际: %v", tc.want, lines)
			}
			for i, want := range tc.want {
				if lines[i] != want {
					t.Fatalf("第 %d 行不符: 期望 %q 实际 %q\n完整 diff:\n%s", i+1, want, lines[i], got)
				}
			}
		})
	}
}

func TestUnifiedLineDiffLarge(t *testing.T) {
	// 超大规模退化：整段先删后加，不 panic、不丢行
	var oldB, newB strings.Builder
	for i := 0; i < 1200; i++ {
		oldB.WriteString("old line\n")
		newB.WriteString("new line\n")
	}
	got := unifiedLineDiff(oldB.String(), newB.String())
	if got == "" {
		t.Fatal("期望非空 diff")
	}
	if strings.Count(got, "- old line") != 1200 || strings.Count(got, "+ new line") != 1200 {
		t.Fatal("大规模退化 diff 行数不完整")
	}
}
