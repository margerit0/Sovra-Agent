package contract_test

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"regexp"
	"sovra/internal/protocol"
	"strings"
	"testing"
)

func TestB10Envelope(t *testing.T) {
	doc, err := os.ReadFile("../../specs/004-local-cloud-continuity/contracts/runner.md")
	if err != nil {
		t.Fatal(err)
	}
	examples := regexp.MustCompile("(?s)"+"```json\\s*(.*?)```").FindAllSubmatch(doc, -1)
	if len(examples) != 3 {
		t.Fatal(len(examples))
	}
	for i, example := range examples {
		dir := protocol.FromRunner
		if i == 1 {
			dir = protocol.FromEngine
		}
		if _, err := protocol.Decode(bytes.NewReader(example[1]), dir); err != nil {
			t.Fatal(i, err)
		}
	}
	notice, tool := string(examples[0][1]), string(examples[1][1])
	for _, bad := range []string{
		notice + "{}", strings.Replace(notice, "sleep", "sleep\xff", 1), strings.Replace(notice, "evt", "\\ud800", 1),
		notice[:20], strings.Replace(notice, "\"v\": 1", "\"v\": 2", 1),
		strings.Replace(notice, "7", "0", 2), strings.Replace(notice, "offline_notice", "unknown", 1),
		strings.Replace(notice, "\"id\"", "\"ID\"", 1), strings.Replace(notice, `"id"`, `"id":"a","\u0069d"`, 1),
		strings.Replace(notice, "sleep", "chat", 1), strings.Replace(notice, `"reason"`, `"reason":"sleep","reason"`, 1),
		strings.Replace(notice, `"reason"`, `"Reason":"sleep","reason"`, 1), strings.Replace(notice, `"reason": "sleep"`, "", 1),
		strings.Replace(tool, "test_login", "shell", 1), strings.Replace(tool, "epoch", "Epoch", 1), strings.Replace(tool, `"action"`, `"action":"unknown","action"`, 1),
	} {
		if _, err := protocol.Decode(strings.NewReader(bad), protocol.FromRunner); err == nil {
			t.Error("accepted", bad)
		}
	}
	if _, err := protocol.Decode(strings.NewReader(notice), protocol.FromEngine); err == nil {
		t.Fatal("direction")
	}
	for _, size := range []int{65535, 65536, 65537} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			msg := strings.Replace(notice, "evt", "甲", 1)
			msg += strings.Repeat(" ", size-len(msg))
			split := strings.Index(msg, "甲") + 1
			var buf bytes.Buffer
			z := gzip.NewWriter(&buf)
			for _, part := range []string{msg[:split], msg[split:]} {
				if _, err := io.WriteString(z, part); err != nil {
					t.Fatal(err)
				}
				if err := z.Flush(); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			r, err := gzip.NewReader(&buf)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			for _, src := range []io.Reader{io.MultiReader(strings.NewReader(msg[:split]), strings.NewReader(msg[split:])), r} {
				got, err := protocol.Decode(src, protocol.FromRunner)
				if (err == nil) != (size <= 65536) || err == nil && got.ID != "甲-17" {
					t.Fatal(size, got.ID, err)
				}
			}
		})
	}
}
