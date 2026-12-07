package servers

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
)

// fakeA2S answers A2S_INFO and A2S_PLAYER, asking for a challenge first like
// current Source servers do.
func fakeA2S(t *testing.T) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	challenge := []byte{1, 2, 3, 4}
	go func() {
		buf := make([]byte, 1400)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			req := buf[:n]
			hdr := []byte{0xFF, 0xFF, 0xFF, 0xFF}
			switch {
			case req[4] == 'T' && !bytes.HasSuffix(req, challenge):
				pc.WriteTo(append(append(hdr, 'A'), challenge...), addr)
			case req[4] == 'T':
				b := append(hdr, 'I', 17)
				for _, s := range []string{"My Server", "map1", "game", "Game"} {
					b = append(append(b, s...), 0)
				}
				b = append(b, 0, 0, 3, 16, 0) // app id, players, max, bots
				pc.WriteTo(b, addr)
			case req[4] == 'U' && !bytes.Equal(req[5:9], challenge):
				pc.WriteTo(append(append(hdr, 'A'), challenge...), addr)
			case req[4] == 'U':
				b := append(hdr, 'D', 2)
				for _, name := range []string{"Ann", "Bob"} {
					b = append(append(append(b, 0), name...), 0)
					b = append(b, 0, 0, 0, 0, 0, 0, 0, 0)
				}
				pc.WriteTo(b, addr)
			}
		}
	}()
	return pc.LocalAddr().String()
}

func TestQueryA2S(t *testing.T) {
	res, err := queryA2S(fakeA2S(t))
	if err != nil {
		t.Fatal(err)
	}
	if res.online != 3 || res.max == nil || *res.max != 16 {
		t.Fatalf("got %+v", res)
	}
	if len(res.names) != 2 || res.names[0] != "Ann" || res.names[1] != "Bob" {
		t.Fatalf("names %q", res.names)
	}
}

func TestQueryMinecraftRefused(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	if _, err := queryMinecraft(addr); err == nil {
		t.Fatal("expected an error with nothing listening")
	}
}

// fakeOpenTTDClients answers "clients" and the max_clients setting the way
// OpenTTD 14 prints them.
func fakeOpenTTDClients(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		read := func() (byte, string) {
			var hdr [3]byte
			if _, err := io.ReadFull(c, hdr[:]); err != nil {
				return 255, ""
			}
			body := make([]byte, binary.LittleEndian.Uint16(hdr[:2])-3)
			io.ReadFull(c, body)
			return hdr[2], string(bytes.SplitN(body, []byte{0}, 2)[0])
		}
		write := func(typ byte, s string) {
			body := []byte(s + "\x00")
			if typ == ottdRcon {
				body = append([]byte{1, 0}, body...)
			}
			pkt := make([]byte, 3)
			binary.LittleEndian.PutUint16(pkt, uint16(3+len(body)))
			pkt[2] = typ
			c.Write(append(pkt, body...))
		}
		read()
		write(ottdWelcome, "srv")
		for {
			typ, cmd := read()
			if typ != ottdAdminRcon {
				return
			}
			switch cmd {
			case "clients":
				write(ottdRcon, "Client #3  name: 'Ann'  company: 1  IP: 192.168.1.20")
				write(ottdRcon, "Client #4  name: 'Bob Smith'  company: 255  IP: 100.64.0.5")
			case "setting network.max_clients":
				write(ottdRcon, "Current value for 'network.max_clients' is '25' (min: 2, max: 255).")
			}
			write(ottdRconEnd, cmd)
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestQueryOpenTTD(t *testing.T) {
	res, err := queryOpenTTD(fakeOpenTTDClients(t), "pw")
	if err != nil {
		t.Fatal(err)
	}
	if res.online != 2 || res.max == nil || *res.max != 25 {
		t.Fatalf("got %+v", res)
	}
	if len(res.names) != 2 || res.names[1] != "Bob Smith" {
		t.Fatalf("names %q", res.names)
	}
}
