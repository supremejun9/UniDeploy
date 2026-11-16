package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/unideploy/unideploy/internal/metrics"
)

// 19c：下载流边发边算 SHA-256，读尽比对登记值；不匹配只记指标（已发送内容不可撤回）

func shaHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestVerifyingReaderMatches(t *testing.T) {
	content := "artifact-binary-content"
	before := testutil.ToFloat64(metrics.ArtifactDownloadCorruptionTotal)
	vr := newVerifyingReader(strings.NewReader(content), "a-1", shaHex(content))
	got, err := io.ReadAll(vr)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if string(got) != content {
		t.Fatalf("内容被篡改: %q", got)
	}
	if after := testutil.ToFloat64(metrics.ArtifactDownloadCorruptionTotal); after != before {
		t.Fatalf("校验通过不应计数，增幅 %v", after-before)
	}
}

func TestVerifyingReaderDetectsMismatch(t *testing.T) {
	before := testutil.ToFloat64(metrics.ArtifactDownloadCorruptionTotal)
	vr := newVerifyingReader(strings.NewReader("corrupted-bytes"), "a-2", shaHex("expected-bytes"))
	// 分片读取也必须在 EOF 时完成校验
	buf := make([]byte, 4)
	for {
		if _, err := vr.Read(buf); err != nil {
			break
		}
	}
	if after := testutil.ToFloat64(metrics.ArtifactDownloadCorruptionTotal); after != before+1 {
		t.Fatalf("损坏下载应恰好计数 1 次，实际增幅 %v", after-before)
	}
	// 重复 EOF/Read 不重复计数
	_, _ = vr.Read(buf)
	if after := testutil.ToFloat64(metrics.ArtifactDownloadCorruptionTotal); after != before+1 {
		t.Fatal("校验只应在首次 EOF 计数")
	}
}

func TestVerifyingReaderCaseInsensitiveHexAndClose(t *testing.T) {
	content := "data"
	closer := io.NopCloser(bytes.NewReader([]byte(content)))
	vr := newVerifyingReader(closer, "a-3", strings.ToUpper(shaHex(content)))
	if _, err := io.ReadAll(vr); err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if err := vr.Close(); err != nil {
		t.Fatalf("Close 应透传底层 reader: %v", err)
	}
}
