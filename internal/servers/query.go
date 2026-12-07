package servers

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/chezokid44/game-server-system/internal/templates"
)

// Players is how many players are on a running server.
type Players struct {
	// Supported is false when the game's template has no query method; the
	// count is then unknown.
	Supported bool `json:"supported"`
	// Online is nil until the first successful query.
	Online *int `json:"online"`
	// Max is the player limit, when the game reports it.
	Max *int `json:"max,omitempty"`
	// Names lists players when the game reports them (Minecraft shows at
	// most 12).
	Names     []string   `json:"names,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// queryResult is what one query returns.
type queryResult struct {
	online int
	max    *int
	names  []string
}

// QueryInterval is how often a running server is asked for its players
// while someone is looking at its status.
var QueryInterval = 10 * time.Second

const queryTimeout = 4 * time.Second

// playerCache remembers the last query for one process.
type playerCache struct {
	cmd      *exec.Cmd
	players  Players
	inFlight bool
	last     time.Time
}

// playersLocked returns the cached player count and starts a new query in
// the background when the cache is stale. Caller holds s.mu.
func (s *Server) playersLocked(t *templates.Template) *Players {
	if s.state != StateRunning || s.cmd == nil {
		return nil
	}
	q := t.Query
	if q.Type == "" || q.Type == "none" {
		return &Players{Supported: false}
	}
	if s.pcache == nil || s.pcache.cmd != s.cmd {
		s.pcache = &playerCache{cmd: s.cmd, players: Players{Supported: true}}
	}
	c := s.pcache
	if !c.inFlight && time.Since(c.last) >= QueryInterval {
		c.inFlight = true
		c.last = time.Now()
		port, secret := s.cfg.Ports[q.Port], s.cfg.Secret
		go func() {
			res, err := runQuery(q.Type, port, secret)
			now := time.Now().UTC()
			s.mu.Lock()
			defer s.mu.Unlock()
			c.inFlight = false
			c.last = time.Now()
			c.players.CheckedAt = &now
			if err != nil {
				c.players.Error = err.Error()
				return
			}
			online := res.online
			c.players.Online = &online
			c.players.Max = res.max
			c.players.Names = res.names
			c.players.Error = ""
		}()
	}
	p := c.players
	p.Names = append([]string(nil), p.Names...)
	return &p
}

func runQuery(typ string, port int, secret string) (queryResult, error) {
	if port <= 0 {
		return queryResult{}, errors.New("query port is not set")
	}
	switch typ {
	case templates.QueryMinecraft:
		return queryMinecraft(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	case templates.QueryOpenTTDAdmin:
		return queryOpenTTD(port, secret)
	case templates.QueryA2S:
		return queryA2S(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	}
	return queryResult{}, fmt.Errorf("unknown query type %q", typ)
}

// ---- Minecraft Java: server list ping ----

func writeVarInt(b *bytes.Buffer, v int32) {
	u := uint32(v)
	for {
		if u&^0x7F == 0 {
			b.WriteByte(byte(u))
			return
		}
		b.WriteByte(byte(u&0x7F | 0x80))
		u >>= 7
	}
}

func readVarInt(r io.ByteReader) (int32, error) {
	var v uint32
	for i := 0; i < 5; i++ {
		c, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint32(c&0x7F) << (7 * i)
		if c&0x80 == 0 {
			return int32(v), nil
		}
	}
	return 0, errors.New("varint too long")
}

func queryMinecraft(addr string) (queryResult, error) {
	conn, err := net.DialTimeout("tcp", addr, queryTimeout)
	if err != nil {
		return queryResult{}, fmt.Errorf("connecting to the game port: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(queryTimeout))
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)

	packet := func(body []byte) []byte {
		var b bytes.Buffer
		writeVarInt(&b, int32(len(body)))
		b.Write(body)
		return b.Bytes()
	}
	var hs bytes.Buffer
	writeVarInt(&hs, 0x00) // handshake
	writeVarInt(&hs, -1)   // protocol version: any, for a status ping
	writeVarInt(&hs, int32(len(host)))
	hs.WriteString(host)
	_ = binary.Write(&hs, binary.BigEndian, uint16(port))
	writeVarInt(&hs, 1) // next state: status
	out := append(packet(hs.Bytes()), packet([]byte{0x00})...)
	if _, err := conn.Write(out); err != nil {
		return queryResult{}, err
	}

	r := bufio.NewReader(conn)
	length, err := readVarInt(r)
	if err != nil {
		return queryResult{}, fmt.Errorf("reading status: %w", err)
	}
	if length <= 0 || length > 1<<21 {
		return queryResult{}, errors.New("bad status reply")
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return queryResult{}, fmt.Errorf("reading status: %w", err)
	}
	br := bytes.NewReader(body)
	if id, err := readVarInt(br); err != nil || id != 0 {
		return queryResult{}, errors.New("bad status reply")
	}
	n, err := readVarInt(br)
	if err != nil || n < 0 || int(n) > br.Len() {
		return queryResult{}, errors.New("bad status reply")
	}
	js := make([]byte, n)
	_, _ = io.ReadFull(br, js)
	var st struct {
		Players *struct {
			Max    int `json:"max"`
			Online int `json:"online"`
			Sample []struct {
				Name string `json:"name"`
			} `json:"sample"`
		} `json:"players"`
	}
	if err := json.Unmarshal(js, &st); err != nil {
		return queryResult{}, fmt.Errorf("bad status JSON: %w", err)
	}
	if st.Players == nil {
		return queryResult{}, errors.New("the server hides its player count")
	}
	res := queryResult{online: st.Players.Online, max: &st.Players.Max}
	for _, p := range st.Players.Sample {
		// Plugins sometimes put text lines in the sample; real players
		// have names without spaces or formatting codes.
		if p.Name != "" && !strings.ContainsAny(p.Name, " §") {
			res.names = append(res.names, p.Name)
		}
	}
	return res, nil
}

// ---- OpenTTD: "clients" over the admin port ----

var (
	ottdClientLine = regexp.MustCompile(`^Client #(\d+)\s+name: '(.*)'\s+company: .*IP: (.*)$`)
	ottdSettingVal = regexp.MustCompile(`(?i)value for '[^']*' is:? '?(\d+)'?`)
)

func queryOpenTTD(port int, secret string) (queryResult, error) {
	var res queryResult
	err := openttdAdminCommands(port, secret, []string{"clients", "setting network.max_clients"}, func(i int, line string) {
		switch i {
		case 0:
			m := ottdClientLine.FindStringSubmatch(strings.TrimSpace(line))
			if m == nil || strings.TrimSpace(m[3]) == "server" {
				return // the server's own entry in a non-dedicated game
			}
			res.online++
			res.names = append(res.names, m[2])
		case 1:
			if m := ottdSettingVal.FindStringSubmatch(line); m != nil {
				if v, err := strconv.Atoi(m[1]); err == nil {
					res.max = &v
				}
			}
		}
	})
	return res, err
}

// ---- Steam / Source: A2S_INFO and A2S_PLAYER ----

var a2sHeader = []byte{0xFF, 0xFF, 0xFF, 0xFF}

func a2sRequest(conn net.Conn, req []byte, want byte) ([]byte, error) {
	buf := make([]byte, 1400)
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := conn.Write(req); err != nil {
			return nil, err
		}
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		b := buf[:n]
		if len(b) < 5 || !bytes.Equal(b[:4], a2sHeader) {
			return nil, errors.New("bad A2S reply (split replies are not supported)")
		}
		switch b[4] {
		case want:
			return append([]byte(nil), b[5:]...), nil
		case 'A': // challenge: repeat the request with it
			if len(b) < 9 {
				return nil, errors.New("bad A2S challenge")
			}
			ch := b[5:9]
			switch req[4] {
			case 'T':
				base := req
				if len(base) > 25 { // already has a challenge
					base = base[:len(base)-4]
				}
				req = append(append([]byte(nil), base...), ch...)
			default:
				req = append(append([]byte(nil), req[:5]...), ch...)
			}
		default:
			return nil, fmt.Errorf("unexpected A2S reply type %q", b[4])
		}
	}
	return nil, errors.New("A2S challenge not accepted")
}

func a2sString(b []byte) (string, []byte, error) {
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return "", nil, errors.New("bad A2S string")
	}
	return string(b[:i]), b[i+1:], nil
}

func queryA2S(addr string) (queryResult, error) {
	conn, err := net.DialTimeout("udp", addr, queryTimeout)
	if err != nil {
		return queryResult{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(queryTimeout))

	info, err := a2sRequest(conn, append(append([]byte(nil), a2sHeader...), append([]byte("TSource Engine Query"), 0)...), 'I')
	if err != nil {
		return queryResult{}, fmt.Errorf("A2S_INFO: %w", err)
	}
	if len(info) < 1 {
		return queryResult{}, errors.New("bad A2S_INFO reply")
	}
	// Skip the protocol byte, then the name, map, folder and game strings.
	b := info[1:]
	for i := 0; i < 4; i++ {
		if _, b, err = a2sString(b); err != nil {
			return queryResult{}, err
		}
	}
	if len(b) < 4 {
		return queryResult{}, errors.New("bad A2S_INFO reply")
	}
	maxPlayers := int(b[3])
	res := queryResult{online: int(b[2]), max: &maxPlayers}

	// Names are a bonus: many games answer A2S_INFO but not A2S_PLAYER.
	_ = conn.SetDeadline(time.Now().Add(queryTimeout))
	pl, err := a2sRequest(conn, append(append([]byte(nil), a2sHeader...), 'U', 0xFF, 0xFF, 0xFF, 0xFF), 'D')
	if err == nil && len(pl) > 0 {
		count := int(pl[0])
		b := pl[1:]
		for i := 0; i < count && len(b) > 1; i++ {
			var name string
			if name, b, err = a2sString(b[1:]); err != nil || len(b) < 8 {
				break
			}
			b = b[8:] // score, duration
			if name != "" {
				res.names = append(res.names, name)
			}
		}
	}
	return res, nil
}
