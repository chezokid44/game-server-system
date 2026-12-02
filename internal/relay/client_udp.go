package relay

import (
	"errors"
	"net"
	"sync"
	"time"
)

// agentUDP carries UDP between the relay and local game servers. Each
// player (relay port + client ID) gets its own local socket, so the game
// sees one address per player.
type agentUDP struct {
	cs *clientSession

	mu      sync.Mutex
	conn    net.Conn
	wmu     sync.Mutex
	clients map[uint64]*udpLocal
	closed  bool
}

type udpLocal struct {
	conn *net.UDPConn
	last time.Time
}

func newAgentUDP(cs *clientSession) *agentUDP {
	return &agentUDP{cs: cs, clients: map[uint64]*udpLocal{}}
}

func (u *agentUDP) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	if u.conn != nil {
		_ = u.conn.Close()
	}
	for k, c := range u.clients {
		_ = c.conn.Close()
		delete(u.clients, k)
	}
}

// run keeps the UDP stream to the relay open for the session's lifetime.
func (u *agentUDP) run() {
	ctx := u.cs.ctx
	go u.expireLoop()
	for ctx.Err() == nil {
		conn, err := u.cs.c.dial(ctx)
		if err == nil {
			lc := newLineConn(conn)
			if err = lc.write(hello{Type: "udp", Session: u.cs.id}); err == nil {
				u.mu.Lock()
				if u.closed {
					u.mu.Unlock()
					_ = conn.Close()
					return
				}
				u.conn = conn
				u.mu.Unlock()
				u.readLoop(lc.bufferedConn())
			}
			_ = conn.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (u *agentUDP) readLoop(c net.Conn) {
	buf := make([]byte, 65535)
	for {
		port, id, payload, err := readFrame(c, buf)
		if err != nil {
			return
		}
		lc := u.local(port, id)
		if lc != nil {
			_, _ = lc.conn.Write(payload)
		}
	}
}

func (u *agentUDP) local(port int, id uint32) *udpLocal {
	key := uint64(port)<<32 | uint64(id)
	u.mu.Lock()
	if l := u.clients[key]; l != nil {
		l.last = time.Now()
		u.mu.Unlock()
		return l
	}
	u.mu.Unlock()
	u.cs.mu.Lock()
	t, ok := u.cs.targets[Forward{Proto: ProtoUDP, Port: port}.key()]
	u.cs.mu.Unlock()
	if !ok {
		return nil
	}
	raddr, err := net.ResolveUDPAddr("udp", t.Local)
	if err != nil {
		return nil
	}
	conn, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return nil
	}
	l := &udpLocal{conn: conn, last: time.Now()}
	u.mu.Lock()
	if u.closed || len(u.clients) >= maxUDPClients {
		u.mu.Unlock()
		_ = conn.Close()
		return nil
	}
	u.clients[key] = l
	u.mu.Unlock()
	go u.replies(port, id, key, l)
	return l
}

// replies sends the game's answers back to the relay.
func (u *agentUDP) replies(port int, id uint32, key uint64, l *udpLocal) {
	buf := make([]byte, 65535)
	for {
		n, err := l.conn.Read(buf)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				// Usually ICMP "port unreachable" while the game is not
				// running yet: keep the socket for the next try.
				time.Sleep(100 * time.Millisecond)
				continue
			}
			u.mu.Lock()
			if u.clients[key] == l {
				delete(u.clients, key)
			}
			u.mu.Unlock()
			return
		}
		u.mu.Lock()
		l.last = time.Now()
		c := u.conn
		u.mu.Unlock()
		if c != nil {
			_ = writeFrame(c, &u.wmu, port, id, buf[:n])
		}
	}
}

func (u *agentUDP) expireLoop() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-u.cs.ctx.Done():
			return
		case <-t.C:
		}
		u.mu.Lock()
		for k, l := range u.clients {
			if time.Since(l.last) > udpIdle {
				_ = l.conn.Close()
				delete(u.clients, k)
			}
		}
		u.mu.Unlock()
	}
}
