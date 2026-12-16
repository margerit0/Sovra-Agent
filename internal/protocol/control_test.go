package protocol

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"testing"
)

func TestB10Frames(t *testing.T) {
	// 用独立构造的客户端帧，分片边界落在汉字中间。
	const notice = `{"v":1,"id":"甲","device_id":"pc","type":"offline_notice","generation":1,"body":{"reason":"sleep"}}`
	frame := func(op byte, data string) []byte {
		b := []byte{op}
		if len(data) < 126 {
			b = append(b, 128|byte(len(data)))
		} else {
			b = binary.BigEndian.AppendUint16(append(b, 254), uint16(len(data)))
		}
		mask := []byte{1, 2, 3, 4}
		b = append(b, mask...)
		for i := 0; i < len(data); i++ {
			b = append(b, data[i]^mask[i%4])
		}
		return b
	}
	read := func(b []byte) ([]byte, error) { return (&Control{reader: bufio.NewReader(bytes.NewReader(b))}).read() }
	for _, n := range []int{65535, 65536, 65537} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			msg := notice + strings.Repeat(" ", n-len(notice))
			at := strings.Index(msg, "甲") + 1
			b := append(frame(1, msg[:at]), frame(138, "")...)
			data, err := read(append(b, frame(128, msg[at:])...))
			if n > MaxMessage {
				if err != ErrEnvelope {
					t.Fatal(err)
				}
				return
			}
			if err != nil || string(data) != msg {
				t.Fatal(len(data), err)
			}
			if e, err := Decode(bytes.NewReader(data), FromRunner); err != nil || e.ID != "甲" {
				t.Fatal(e, err)
			}
		})
	}
	for _, bad := range [][]byte{{129, 0}, {129, 255, 255, 255, 255, 255, 255, 255, 255, 255}, frame(128, ""), frame(130, ""), frame(193, ""), frame(9, ""), append(frame(1, ""), frame(129, "")...)} {
		if _, err := read(bad); err != ErrEnvelope {
			t.Fatal(bad, err)
		}
	}
}

func TestB10Downlink(t *testing.T) {
	const registered = `{"v":1,"id":"r","device_id":"pc","type":"registered","generation":2,"body":{"trust_rev":1,"roles":[],"workspace_refs":[],"slots":0}}`
	const receipt = `{"v":1,"id":"a","device_id":"pc","type":"recorded","generation":2,"body":{"ref_id":"n"}}`
	frame := func(msg string) []byte {
		if len(msg) < 126 {
			return append([]byte{129, byte(len(msg))}, msg...)
		}
		return append(binary.BigEndian.AppendUint16([]byte{129, 126}, uint16(len(msg))), msg...)
	}
	for _, bad := range []string{registered, strings.Replace(receipt, "pc", "other", 1), strings.Replace(receipt, ":2", ":1", 1)} {
		local, peer := net.Pipe()
		peer.Close()
		stream := append(frame(registered), frame(bad)...)
		c := &Control{registration: Envelope{ID: "r", Type: "register", DeviceID: "pc"}, client: true, conn: local, reader: bufio.NewReader(bytes.NewReader(stream))}
		if _, err := c.Receive(); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Receive(); err != ErrEnvelope {
			t.Error("accepted invalid downlink", bad, err)
		}
		c.Close()
	}
}
