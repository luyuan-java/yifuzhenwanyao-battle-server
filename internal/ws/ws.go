package ws

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	OpContinuation = 0x0
	OpText         = 0x1
	OpBinary       = 0x2
	OpClose        = 0x8
	OpPing         = 0x9
	OpPong         = 0xA

	wsMagicGUID       = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxFramePayload   = 1 << 20 // 1 MiB 协议硬上限
	defaultMsgLimit   = 16 << 10 // 16 KiB 默认客户端单消息体上限，防恶意大包
)

// Conn 封装一条符合 RFC 6455 的服务端 WebSocket 连接，兼容浏览器 / Unity WebGL / 微信小游戏 / 抖音小游戏 / C# ClientWebSocket。
type Conn struct {
	netConn         net.Conn
	rw              *bufio.ReadWriter
	writeMu         sync.Mutex
	closed          bool
	closeMu         sync.Mutex
	maxMessageBytes int
}

// SetMaxMessageBytes 设置客户端单条文本消息字节上限（防恶意超大 JSON 负载攻击）。
func (c *Conn) SetMaxMessageBytes(limit int) {
	if limit > 0 && limit <= maxFramePayload {
		c.maxMessageBytes = limit
	}
}

func (c *Conn) messageLimit() int {
	if c.maxMessageBytes > 0 {
		return c.maxMessageBytes
	}
	return defaultMsgLimit
}

// Upgrade 将 HTTP 请求升级为标准 RFC 6455 WebSocket 连接。
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, errors.New("missing websocket upgrade header")
	}
	connHdr := strings.ToLower(r.Header.Get("Connection"))
	if !strings.Contains(connHdr, "upgrade") {
		return nil, errors.New("missing connection upgrade header")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("response writer does not support hijack")
	}

	netConn, rw, err := hj.Hijack()
	if err != nil {
		return nil, fmt.Errorf("hijack failed: %w", err)
	}

	accept := computeAcceptKey(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("write handshake failed: %w", err)
	}
	if err := rw.Flush(); err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("flush handshake failed: %w", err)
	}
	return &Conn{netConn: netConn, rw: rw}, nil
}

func computeAcceptKey(key string) string {
	h := sha1.New()
	h.Write([]byte(key + wsMagicGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// ReadText 读取下一条完整的文本消息，自动响应 Ping 并处理分片帧。
func (c *Conn) ReadText() ([]byte, error) {
	var assembled []byte
	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case OpPing:
			_ = c.WriteFrame(OpPong, payload)
			continue
		case OpPong:
			continue
		case OpClose:
			_ = c.WriteFrame(OpClose, nil)
			return nil, io.EOF
		case OpText, OpBinary:
			assembled = append(assembled[:0], payload...)
			if fin {
				return assembled, nil
			}
		case OpContinuation:
			assembled = append(assembled, payload...)
			if len(assembled) > c.messageLimit() {
				return nil, errors.New("assembled websocket message too large")
			}
			if fin {
				return assembled, nil
			}
		default:
			return nil, fmt.Errorf("unsupported websocket opcode: %d", opcode)
		}
	}
}

func (c *Conn) readFrame() (bool, byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.rw, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin := (hdr[0] & 0x80) != 0
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > uint64(c.messageLimit()) {
		return false, 0, nil, fmt.Errorf("websocket frame too large: %d (limit=%d)", length, c.messageLimit())
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(c.rw, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}

	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(c.rw, payload); err != nil {
			return false, 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}
	}
	return fin, opcode, payload, nil
}

// WriteText 线程安全地发送一条文本帧（服务端帧按 RFC 6455 不加掩码）。
func (c *Conn) WriteText(data []byte) error {
	return c.WriteFrame(OpText, data)
}

// WriteFrame 线程安全地写出单帧并设置写超时防止慢连接阻塞。
func (c *Conn) WriteFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	_ = c.netConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 0xFFFF:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}

	if _, err := c.netConn.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.netConn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// Close 幂等关闭底层网络连接。
func (c *Conn) Close() error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()
	return c.netConn.Close()
}
