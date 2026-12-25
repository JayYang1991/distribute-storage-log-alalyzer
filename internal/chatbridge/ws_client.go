package chatbridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WSConn is a minimal pure-stdlib RFC 6455 WebSocket client connection.
type WSConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
	closeMu sync.Mutex
	closed  bool
}

// DialWS opens a WebSocket (ws:// or wss://) connection with optional custom HTTP headers.
func DialWS(ctx context.Context, rawURL string, headers map[string]string) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid ws url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "ws" && scheme != "wss" {
		return nil, fmt.Errorf("unsupported websocket scheme: %s", u.Scheme)
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}

	var dialer net.Dialer
	netConn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("ws dial failed: %w", err)
	}
	if scheme == "wss" {
		tlsConn := tls.Client(netConn, &tls.Config{ServerName: u.Hostname()})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = netConn.Close()
			return nil, fmt.Errorf("ws tls handshake failed: %w", err)
		}
		netConn = tlsConn
	}

	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		_ = netConn.Close()
		return nil, err
	}
	wsKey := base64.StdEncoding.EncodeToString(keyBytes)

	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "GET %s HTTP/1.1\r\n", reqURI)
	fmt.Fprintf(&sb, "Host: %s\r\n", u.Host)
	sb.WriteString("Upgrade: websocket\r\n")
	sb.WriteString("Connection: Upgrade\r\n")
	fmt.Fprintf(&sb, "Sec-WebSocket-Key: %s\r\n", wsKey)
	sb.WriteString("Sec-WebSocket-Version: 13\r\n")
	for k, v := range headers {
		if strings.TrimSpace(k) != "" {
			fmt.Fprintf(&sb, "%s: %s\r\n", strings.TrimSpace(k), v)
		}
	}
	sb.WriteString("\r\n")

	if deadline, ok := ctx.Deadline(); ok {
		_ = netConn.SetDeadline(deadline)
	} else {
		_ = netConn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	if _, err := io.WriteString(netConn, sb.String()); err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws handshake write failed: %w", err)
	}

	br := bufio.NewReader(netConn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws handshake read failed: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws handshake unexpected status: %s", resp.Status)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		_ = netConn.Close()
		return nil, errors.New("ws handshake missing Upgrade: websocket header")
	}
	h := sha1.New()
	_, _ = io.WriteString(h, wsKey+wsGUID)
	expectedAccept := base64.StdEncoding.EncodeToString(h.Sum(nil))
	if resp.Header.Get("Sec-WebSocket-Accept") != expectedAccept {
		_ = netConn.Close()
		return nil, errors.New("ws handshake invalid Sec-WebSocket-Accept")
	}
	_ = netConn.SetDeadline(time.Time{})

	return &WSConn{conn: netConn, br: br}, nil
}

// WriteText sends a masked RFC 6455 text frame.
func (c *WSConn) WriteText(msg string) error {
	return c.writeFrame(0x1, []byte(msg))
}

func (c *WSConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.isClosed() {
		return errAdapterClosed
	}
	header := make([]byte, 0, 14)
	header = append(header, 0x80|(opcode&0x0F))
	n := len(payload)
	switch {
	case n <= 125:
		header = append(header, 0x80|byte(n))
	case n <= 65535:
		header = append(header, 0x80|126, byte(n>>8), byte(n))
	default:
		header = append(header, 0x80|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, ext[:]...)
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	header = append(header, mask[:]...)
	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ mask[i%4]
	}
	buf := make([]byte, len(header)+len(masked))
	copy(buf, header)
	copy(buf[len(header):], masked)
	_, err := c.conn.Write(buf)
	return err
}

// ReadMessage reads the next complete text or binary message, transparently handling Ping/Pong and fragmentation.
func (c *WSConn) ReadMessage(ctx context.Context) (opcode byte, payload []byte, err error) {
	done := make(chan struct{})
	if ctx != nil && ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = c.conn.SetReadDeadline(time.Now())
			case <-done:
			}
		}()
		defer close(done)
	}

	var fragOpcode byte
	var fragBuf []byte
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			if c.isClosed() {
				return 0, nil, errAdapterClosed
			}
			return 0, nil, err
		}
		fin := (hdr[0] & 0x80) != 0
		op := hdr[0] & 0x0F
		masked := (hdr[1] & 0x80) != 0
		plen := uint64(hdr[1] & 0x7F)
		switch plen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			plen = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			plen = binary.BigEndian.Uint64(ext[:])
		}
		if plen > 16<<20 {
			return 0, nil, fmt.Errorf("ws frame too large: %d", plen)
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}
		data := make([]byte, plen)
		if plen > 0 {
			if _, err := io.ReadFull(c.br, data); err != nil {
				return 0, nil, err
			}
			if masked {
				for i := range data {
					data[i] ^= mask[i%4]
				}
			}
		}

		switch op {
		case 0x8: // Close
			_ = c.writeFrame(0x8, nil)
			return 0x8, data, io.EOF
		case 0x9: // Ping -> auto Pong
			_ = c.writeFrame(0xA, data)
			continue
		case 0xA: // Pong
			continue
		case 0x0: // Continuation
			fragBuf = append(fragBuf, data...)
			if fin {
				return fragOpcode, fragBuf, nil
			}
		default: // Text (0x1) or Binary (0x2)
			if fin {
				return op, data, nil
			}
			fragOpcode = op
			fragBuf = append(fragBuf[:0], data...)
		}
	}
}

func (c *WSConn) isClosed() bool {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	return c.closed
}

// Close sends a WebSocket close frame and closes the underlying socket.
func (c *WSConn) Close() error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()
	_ = c.writeFrame(0x8, nil)
	return c.conn.Close()
}
