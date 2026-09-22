package jenkins

import "testing"

func TestStageLogText(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"plain", "+ set -eu\n[INFO] compile ok\n", "+ set -eu\n[INFO] compile ok\n"},
		{"timestamp", `<span class="timestamp"><b>10:29:00</b> </span><span style="display: none">[2026-09-20T02:29:00Z]</span>+ set -eu`, "10:29:00 + set -eu"},
		{"nested hidden", `a<span style="color: red; DISPLAY : none !important"><span><b>secret</b></span>hidden</span>b`, "ab"},
		{"hidden attribute", `a<span hidden>secret</span>b`, "ab"},
		{"formatting", `<span class="ansi-red">failed</span> <a href="https://example.com">details</a><br/>next`, "failed details\nnext"},
		{"escaped output", `&lt;project&gt; &amp;&amp; &quot;ok&quot; &amp;lt;tag&amp;gt;`, `<project> && "ok" &lt;tag&gt;`},
		{"literal output", "List<String> <project>value</project>\nx < 3 && y > 1\n", "List<String> <project>value</project>\nx < 3 && y > 1\n"},
		{"escaped markup stays text", `&lt;span style=&quot;display:none&quot;&gt;keep&lt;/span&gt;`, `<span style="display:none">keep</span>`},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stageLogText(tt.input); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}
