package servers

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
)

// fakeOpenTTDAdmin accepts one admin connection, checks the password and
// answers an rcon command.
func fakeOpenTTDAdmin(t *testing.T, password string) (int, chan string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got := make(chan string, 4)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		read := func() (byte, []string) {
			var hdr [3]byte
			if _, err := io.ReadFull(c, hdr[:]); err != nil {
				return 255, nil
			}
			body := make([]byte, binary.LittleEndian.Uint16(hdr[:2])-3)
			io.ReadFull(c, body)
			parts := bytes.Split(bytes.TrimRight(body, "\x00"), []byte{0})
			var out []string
			for _, p := range parts {
				out = append(out, string(p))
			}
			return hdr[2], out
		}
		write := func(typ byte, body []byte) {
			pkt := make([]byte, 3)
			binary.LittleEndian.PutUint16(pkt, uint16(3+len(body)))
			pkt[2] = typ
			c.Write(append(pkt, body...))
		}
		typ, f := read()
		if typ != ottdAdminJoin || f[0] != password {
			write(ottdServerError, []byte{1})
			return
		}
		write(103, []byte{3}) // PROTOCOL
		write(ottdWelcome, []byte("srv\x00"))
		typ, f = read()
		if typ != ottdAdminRcon {
			return
		}
		got <- f[0]
		write(ottdRcon, append([]byte{1, 0}, []byte("Date: 1950-01-01\x00")...))
		write(ottdRconEnd, []byte(f[0]+"\x00"))
		read()
	}()
	return l.Addr().(*net.TCPAddr).Port, got
}

func TestOpenTTDAdminCommand(t *testing.T) {
	port, got := fakeOpenTTDAdmin(t, "s3cret")
	var lines []string
	if err := openttdAdminCommand(port, "s3cret", "getdate", func(s string) { lines = append(lines, s) }); err != nil {
		t.Fatal(err)
	}
	if cmd := <-got; cmd != "getdate" {
		t.Fatalf("server got %q", cmd)
	}
	if len(lines) != 1 || lines[0] != "Date: 1950-01-01" {
		t.Fatalf("output %q", lines)
	}
}

func TestOpenTTDAdminWrongPassword(t *testing.T) {
	port, _ := fakeOpenTTDAdmin(t, "right")
	if err := openttdAdminCommand(port, "wrong", "getdate", func(string) {}); err == nil {
		t.Fatal("expected login error")
	}
}
