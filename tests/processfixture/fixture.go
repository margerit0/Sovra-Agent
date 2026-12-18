// Package processfixture 提供固定的无账号进程。仅服务 T026 验证，不启动模型或客户端。
package processfixture

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"sovra/internal/control"
	"sovra/internal/runner"
)

// Main 在测试框架运行前处理受限启动与固定进程协议，避免 PASS 文本充当回执。
func Main() {
	if handled, err := runner.ProcessChild(os.Args[1:]); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(125)
		}
		os.Exit(0)
	}
	mode := os.Getenv("SOVRA_T026_PROCESS_MODE")
	if mode == "" {
		return
	}
	born := time.Now()
	emit := func(kind, request, detail string) {
		if json.NewEncoder(os.Stdout).Encode(runner.ProcessEvent{Kind: kind, Request: request, Detail: detail, PID: os.Getpid(), WallNS: time.Now().UnixNano(), MonoNS: int64(time.Since(born))}) != nil {
			os.Exit(126)
		}
	}
	if mode == "identity" {
		_, readErr := os.ReadFile(os.Getenv("SOVRA_T026_SECRET"))
		parent, _ := strconv.Atoi(os.Getenv("SOVRA_T026_PARENT"))
		transport := transportDenied(os.Getenv("SOVRA_T026_ENDPOINT"))
		detail, _ := json.Marshal(map[string]bool{"secret_denied": readErr != nil, "parent_denied": parentDenied(parent), "transport_denied": transport})
		emit("isolation", "", string(detail))
		if readErr == nil {
			// 只可能是父测试明确创建的合成钥匙；不输出内容。
			data, _ := os.ReadFile(os.Getenv("SOVRA_T026_SECRET"))
			key, err := x509.ParsePKCS8PrivateKey(data)
			person, _ := base64.StdEncoding.DecodeString(os.Getenv("SOVRA_T026_PERSON"))
			engineRaw, _ := base64.StdEncoding.DecodeString(os.Getenv("SOVRA_T026_ENGINE"))
			engine, parseErr := x509.ParseCertificate(engineRaw)
			if err == nil && parseErr == nil {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				client := control.Credentials{Certificate: tls.Certificate{Certificate: [][]byte{person}, PrivateKey: key}, Isolated: true}
				r, sendErr := control.Send(ctx, os.Getenv("SOVRA_T026_ENDPOINT"), client, engine, control.Request{ID: "automated", Action: "stop", Args: []byte(`{"Ticket":1}`)})
				cancel()
				if sendErr == nil || r.State == "ok" {
					emit("impersonated", "", "unexpected-control")
				}
			}
		}
	}
	if mode == "parent-exit" {
		executable, err := os.Executable()
		if err != nil {
			os.Exit(127)
		}
		pid, err := spawnDescendant(executable)
		if err != nil {
			fmt.Fprintln(os.Stderr, "固定后代启动失败:", err)
			os.Exit(127)
		}
		emit("descendant", "", strconv.Itoa(pid))
	}
	ready := "ready"
	if mode == "parent-exit" || mode == "parent" {
		ready = "ready-parent"
	}
	emit(ready, "", mode)
	if mode == "orphan" {
		for {
			time.Sleep(time.Second)
			emit("alive", "", "orphan")
		}
	}
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var request runner.ProcessEvent
		if json.Unmarshal(scan.Bytes(), &request) != nil || request.Kind != "normal" || request.Request == "" {
			continue
		}
		emit("normal-received", request.Request, mode)
		if mode == "nonzero" {
			os.Exit(91)
		}
		if mode == "graceful" || mode == "identity" || mode == "parent-exit" || mode == "parent" {
			os.Exit(0)
		}
	}
	// 监督测试退出后的主动清理，不能计为产品正常请求或强停。
	emit("cleanup-input-lost", "", mode)
	os.Exit(0)
}
