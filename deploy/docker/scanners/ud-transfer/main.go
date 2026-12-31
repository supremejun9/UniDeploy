// Package main 提供零外部依赖的静态预签名 HTTP GET/PUT 传输工具（ud-transfer）：
// 供 K8s 构建与安全扫描容器在任意基础镜像（含无 curl 或老旧 OpenSSL 的古董 JDK8 镜像）内
// 流式下载/上传最大 5GiB 的工作区、CodeQL 数据库与 SARIF 报告，内存占用恒定 <8MiB。
package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintf(os.Stderr, "用法: %s <get|put> <src> <dst> [--insecure] [--timeout 60m]\n", os.Args[0])
		os.Exit(2)
	}
	mode := strings.ToLower(strings.TrimSpace(os.Args[1]))
	var rawURL, filePath string
	var positional []string
	insecure := false
	// 默认 60m 以覆盖慢速链路下 5GiB 级别 CodeQL DB / 工作区流式传输，支持 --timeout 或 UD_TRANSFER_TIMEOUT 覆盖
	timeout := 60 * time.Minute
	if envTimeout := strings.TrimSpace(os.Getenv("UD_TRANSFER_TIMEOUT")); envTimeout != "" {
		if d, err := time.ParseDuration(envTimeout); err == nil && d > 0 {
			timeout = d
		}
	}
	for i := 2; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--insecure":
			insecure = true
		case "--timeout":
			if i+1 < len(os.Args) {
				i++
				if d, err := time.ParseDuration(strings.TrimSpace(os.Args[i])); err == nil && d > 0 {
					timeout = d
				}
			}
		case "--url":
			if i+1 < len(os.Args) {
				i++
				rawURL = os.Args[i]
			}
		case "--out", "--in":
			if i+1 < len(os.Args) {
				i++
				filePath = os.Args[i]
			}
		default:
			positional = append(positional, os.Args[i])
		}
	}
	var arg1, arg2 string
	if rawURL != "" && filePath != "" {
		if mode == "get" {
			arg1, arg2 = rawURL, filePath
		} else {
			arg1, arg2 = filePath, rawURL
		}
	} else if len(positional) >= 2 {
		arg1, arg2 = positional[0], positional[1]
	} else {
		fmt.Fprintf(os.Stderr, "用法: %s <get|put> <src> <dst> [--insecure]\n", os.Args[0])
		os.Exit(2)
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // 显式内网自签选项
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}

	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		switch mode {
		case "get":
			lastErr = doGet(client, arg1, arg2)
		case "put":
			lastErr = doPut(client, arg1, arg2)
		default:
			fmt.Fprintf(os.Stderr, "不支持的操作: %s（仅支持 get / put）\n", mode)
			os.Exit(2)
		}
		if lastErr == nil {
			return
		}
		if attempt < 3 {
			time.Sleep(time.Duration(attempt*2) * time.Second)
		}
	}
	fmt.Fprintf(os.Stderr, "ud-transfer %s 失败（已重试 3 次）: %v\n", mode, lastErr)
	os.Exit(1)
}

func doGet(client *http.Client, rawURL, destPath string) error {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if dir := filepath.Dir(destPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmpPath := destPath + ".part"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, destPath)
}

func doPut(client *http.Client, srcPath, rawURL string) error {
	stat, err := os.Stat(srcPath)
	if err != nil {
		return err
	}
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()

	req, err := http.NewRequest(http.MethodPut, rawURL, f)
	if err != nil {
		return err
	}
	req.ContentLength = stat.Size()
	req.GetBody = func() (io.ReadCloser, error) {
		return os.Open(srcPath)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
