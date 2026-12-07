package servers

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

// OpenTTD admin protocol packet types (src/network/core/tcp_admin.h).
const (
	ottdAdminJoin   = 0
	ottdAdminQuit   = 1
	ottdAdminRcon   = 5
	ottdServerError = 102
	ottdWelcome     = 104
	ottdShutdown    = 106
	ottdRcon        = 120
	ottdRconEnd     = 125
)

// openttdAdminCommand runs one console command over OpenTTD's admin port and
// passes each line of output to out.
func openttdAdminCommand(port int, password, command string, out func(string)) error {
	return openttdAdminCommands(port, password, []string{command}, func(_ int, line string) { out(line) })
}

// openttdAdminCommands runs console commands one after another in a single
// admin session. out gets the index of the command each line answers.
func openttdAdminCommands(port int, password string, commands []string, out func(int, string)) error {
	if port == 0 || password == "" {
		return errors.New("admin console is not configured")
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		return fmt.Errorf("connecting to OpenTTD admin port: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	send := func(typ byte, strs ...string) error {
		var payload bytes.Buffer
		for _, s := range strs {
			payload.WriteString(s)
			payload.WriteByte(0)
		}
		pkt := make([]byte, 3, 3+payload.Len())
		binary.LittleEndian.PutUint16(pkt, uint16(3+payload.Len()))
		pkt[2] = typ
		_, err := conn.Write(append(pkt, payload.Bytes()...))
		return err
	}
	recv := func() (byte, []byte, error) {
		var hdr [3]byte
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			return 0, nil, err
		}
		size := int(binary.LittleEndian.Uint16(hdr[:2]))
		if size < 3 {
			return 0, nil, errors.New("bad admin packet")
		}
		body := make([]byte, size-3)
		_, err := io.ReadFull(conn, body)
		return hdr[2], body, err
	}

	if err := send(ottdAdminJoin, password, "gsagent", Version); err != nil {
		return err
	}
	for {
		typ, body, err := recv()
		if err != nil {
			return fmt.Errorf("OpenTTD admin login: %w", err)
		}
		if typ == ottdServerError {
			return errors.New("OpenTTD refused the admin login")
		}
		if typ == ottdWelcome {
			break
		}
		_ = body
	}
	for i, command := range commands {
		if err := send(ottdAdminRcon, command); err != nil {
			return err
		}
	read:
		for {
			typ, body, err := recv()
			if err != nil {
				// "quit" closes the connection without RCON_END.
				return nil
			}
			switch typ {
			case ottdRcon:
				if len(body) > 2 {
					out(i, string(bytes.TrimRight(body[2:], "\x00")))
				}
			case ottdShutdown:
				return nil
			case ottdRconEnd:
				break read
			}
		}
	}
	_ = send(ottdAdminQuit)
	return nil
}
