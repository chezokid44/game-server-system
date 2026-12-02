// Package relay implements the VPS relay: a small server on a public machine
// (for example a cheap Linux VPS) that home-hosted agents dial out to. The
// relay listens on the public game ports and forwards players' TCP and UDP
// traffic down the agent's outbound tunnel, so the home network needs no open
// ports, DDNS or static IP, and players only ever see the relay's address.
//
// Every connection between agent and relay is TLS, pinned to the relay's
// certificate fingerprint. An agent keeps one control connection open, opens
// one extra connection per forwarded TCP connection, and one connection that
// carries all UDP datagrams.
package relay

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// DefaultPort is the relay's tunnel port that agents dial.
const DefaultPort = 7835

// Protocol names used in forwards.
const (
	ProtoTCP   = "tcp"
	ProtoUDP   = "udp"
	ProtoHTTPS = "https" // the agent's web panel and API, TLS terminated at the relay
)

const (
	pingInterval = 20 * time.Second
	readTimeout  = 65 * time.Second
	helloTimeout = 15 * time.Second
	udpIdle      = 3 * time.Minute
	maxLine      = 1 << 20
)

// hello is the first message on every connection from the agent.
type hello struct {
	Type    string `json:"type"` // control, data or udp
	Token   string `json:"token,omitempty"`
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Session string `json:"session,omitempty"`
	ID      string `json:"id,omitempty"`
}

// helloReply answers a control hello.
type helloReply struct {
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	Session    string `json:"session,omitempty"`
	PublicHost string `json:"public_host,omitempty"`
	Version    string `json:"version,omitempty"`
}

// Forward asks the relay to listen on a public port.
type Forward struct {
	Proto string `json:"proto"`
	Port  int    `json:"port"`
}

func (f Forward) key() string { return fmt.Sprintf("%s/%d", f.Proto, f.Port) }

// ForwardResult says whether the relay could open a forward.
type ForwardResult struct {
	Forward
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// msg is a control-connection message, in either direction.
type msg struct {
	Type     string          `json:"type"` // forwards, conn, ping, pong
	Forwards []Forward       `json:"forwards,omitempty"`
	Results  []ForwardResult `json:"results,omitempty"`
	// conn: a new public TCP connection the agent should pick up.
	ID           string `json:"id,omitempty"`
	Proto        string `json:"proto,omitempty"`
	Port         int    `json:"port,omitempty"`
	Remote       string `json:"remote,omitempty"`
	TLS          bool   `json:"tls,omitempty"`
	TrustHeaders bool   `json:"trust_headers,omitempty"`
}

// lineConn reads and writes JSON lines; writes are safe from several
// goroutines.
type lineConn struct {
	c  net.Conn
	r  *bufio.Reader
	mu sync.Mutex
}

func newLineConn(c net.Conn) *lineConn {
	return &lineConn{c: c, r: bufio.NewReaderSize(c, 4096)}
}

func (l *lineConn) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err = l.c.Write(b)
	_ = l.c.SetWriteDeadline(time.Time{})
	return err
}

func (l *lineConn) read(v any, timeout time.Duration) error {
	if timeout > 0 {
		_ = l.c.SetReadDeadline(time.Now().Add(timeout))
		defer l.c.SetReadDeadline(time.Time{})
	}
	var line []byte
	for {
		part, isPrefix, err := l.r.ReadLine()
		if err != nil {
			return err
		}
		line = append(line, part...)
		if len(line) > maxLine {
			return errors.New("message too long")
		}
		if !isPrefix {
			break
		}
	}
	return json.Unmarshal(line, v)
}

// bufferedConn returns a net.Conn that first drains what the line reader
// already buffered, so raw data following the hello is not lost.
func (l *lineConn) bufferedConn() net.Conn {
	if l.r.Buffered() == 0 {
		return l.c
	}
	return &prefixConn{Conn: l.c, r: io.MultiReader(io.LimitReader(l.r, int64(l.r.Buffered())), l.c)}
}

type prefixConn struct {
	net.Conn
	r io.Reader
}

func (p *prefixConn) Read(b []byte) (int, error) { return p.r.Read(b) }

// UDP datagrams travel over a TCP stream as frames:
// 2 bytes public port, 4 bytes client ID, 2 bytes length, then the payload.
const frameHeader = 8

func writeFrame(w io.Writer, mu *sync.Mutex, port int, client uint32, payload []byte) error {
	if len(payload) > 0xffff {
		return errors.New("datagram too large")
	}
	buf := make([]byte, frameHeader+len(payload))
	binary.BigEndian.PutUint16(buf[0:2], uint16(port))
	binary.BigEndian.PutUint32(buf[2:6], client)
	binary.BigEndian.PutUint16(buf[6:8], uint16(len(payload)))
	copy(buf[frameHeader:], payload)
	mu.Lock()
	defer mu.Unlock()
	_, err := w.Write(buf)
	return err
}

func readFrame(r io.Reader, buf []byte) (port int, client uint32, payload []byte, err error) {
	var hdr [frameHeader]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return
	}
	port = int(binary.BigEndian.Uint16(hdr[0:2]))
	client = binary.BigEndian.Uint32(hdr[2:6])
	n := int(binary.BigEndian.Uint16(hdr[6:8]))
	if _, err = io.ReadFull(r, buf[:n]); err != nil {
		return
	}
	return port, client, buf[:n], nil
}

// pipe copies both ways until either side closes.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	// Give the other direction a moment to finish, then close both.
	t := time.NewTimer(30 * time.Second)
	select {
	case <-done:
	case <-t.C:
	}
	t.Stop()
	_ = a.Close()
	_ = b.Close()
}

// NormalizeFingerprint lowercases a fingerprint and drops separators.
func NormalizeFingerprint(fp string) string {
	fp = strings.ToLower(fp)
	return strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			return r
		}
		return -1
	}, fp)
}

// ParsePorts parses a list such as "1024-65535" or "25565,3979,27000-27100".
func ParsePorts(s string) ([][2]int, error) {
	var out [][2]int
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi := part, part
		if i := strings.Index(part, "-"); i >= 0 {
			lo, hi = strings.TrimSpace(part[:i]), strings.TrimSpace(part[i+1:])
		}
		var a, b int
		if _, err := fmt.Sscanf(lo, "%d", &a); err != nil {
			return nil, fmt.Errorf("bad port range %q", part)
		}
		if _, err := fmt.Sscanf(hi, "%d", &b); err != nil {
			return nil, fmt.Errorf("bad port range %q", part)
		}
		if a < 1 || b > 65535 || a > b {
			return nil, fmt.Errorf("bad port range %q", part)
		}
		out = append(out, [2]int{a, b})
	}
	return out, nil
}

func portAllowed(ranges [][2]int, p int) bool {
	for _, r := range ranges {
		if p >= r[0] && p <= r[1] {
			return true
		}
	}
	return false
}

func (p *prefixConn) CloseWrite() error {
	if cw, ok := p.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return p.Conn.Close()
}
