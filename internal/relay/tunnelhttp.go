package relay

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// tunnelConn is a forwarded panel connection. RemoteAddr is the player's or
// admin's real address as seen by the relay.
type tunnelConn struct {
	net.Conn
	remote string
	tls    bool // the relay terminated HTTPS
	trust  bool // the relay sits behind a reverse proxy that sets X-Forwarded-*
}

type strAddr string

func (a strAddr) Network() string { return "tcp" }
func (a strAddr) String() string  { return string(a) }

func (t *tunnelConn) RemoteAddr() net.Addr {
	if t.remote == "" {
		return t.Conn.RemoteAddr()
	}
	return strAddr(t.remote)
}

type connKey struct{}

// tunnelHTTP serves the agent's HTTP handler on connections that arrive
// through the relay.
type tunnelHTTP struct {
	srv  *http.Server
	ln   *chanListener
	once sync.Once
}

func newTunnelHTTP(h http.Handler) *tunnelHTTP {
	t := &tunnelHTTP{ln: newChanListener()}
	t.srv = &http.Server{
		Handler:           forwardedHeaders(h),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, connKey{}, c)
		},
	}
	return t
}

func (t *tunnelHTTP) serve(c *tunnelConn) {
	t.once.Do(func() { go func() { _ = t.srv.Serve(t.ln) }() })
	t.ln.push(c)
}

// forwardedHeaders makes requests from the relay look like direct ones:
// X-Forwarded-Proto says whether the relay used HTTPS, and headers sent by
// the client itself are dropped unless the relay is behind a trusted proxy.
func forwardedHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tc, _ := r.Context().Value(connKey{}).(*tunnelConn)
		if tc != nil {
			if tc.trust {
				if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
					ip := strings.TrimSpace(strings.Split(xff, ",")[0])
					if net.ParseIP(ip) != nil {
						r.RemoteAddr = net.JoinHostPort(ip, "0")
					}
				}
			} else {
				r.Header.Del("X-Forwarded-For")
				r.Header.Del("X-Forwarded-Proto")
				r.Header.Del("X-Forwarded-Host")
				if tc.tls {
					r.Header.Set("X-Forwarded-Proto", "https")
				}
			}
		}
		h.ServeHTTP(w, r)
	})
}

// chanListener is a net.Listener fed by push.
type chanListener struct {
	ch     chan net.Conn
	done   chan struct{}
	closed sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{ch: make(chan net.Conn), done: make(chan struct{})}
}

func (l *chanListener) push(c net.Conn) {
	select {
	case l.ch <- c:
	case <-l.done:
		_ = c.Close()
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.closed.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return strAddr("relay") }
