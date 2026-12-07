// fakegame is a stand-in dedicated server used by the tests. It writes a
// "world", prints a ready line, echoes console commands and exits on "stop".
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

// answerPings answers Minecraft server list pings with two players online.
func answerPings(port string) {
	l, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Println("no ping listener:", err)
		return
	}
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			r := bufio.NewReader(c)
			for i := 0; i < 2; i++ { // handshake, status request
				n, err := readVarInt(r)
				if err != nil {
					return
				}
				io.CopyN(io.Discard, r, int64(n))
			}
			js := `{"version":{"name":"fake","protocol":1},"players":{"max":10,"online":2,"sample":[{"name":"Alex","id":"1"},{"name":"Steve","id":"2"}]},"description":{"text":"hi"}}`
			var body bytes.Buffer
			body.WriteByte(0)
			writeVarInt(&body, len(js))
			body.WriteString(js)
			var pkt bytes.Buffer
			writeVarInt(&pkt, body.Len())
			pkt.Write(body.Bytes())
			c.Write(pkt.Bytes())
		}(c)
	}
}

func readVarInt(r io.ByteReader) (int, error) {
	v := 0
	for i := 0; i < 5; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= int(b&0x7F) << (7 * i)
		if b&0x80 == 0 {
			return v, nil
		}
	}
	return 0, fmt.Errorf("varint too long")
}

func writeVarInt(b *bytes.Buffer, v int) {
	for v >= 0x80 {
		b.WriteByte(byte(v&0x7F | 0x80))
		v >>= 7
	}
	b.WriteByte(byte(v))
}

func main() {
	fmt.Println("fakegame starting with args:", strings.Join(os.Args[1:], " "))
	os.MkdirAll("world", 0o755)
	if _, err := os.Stat("world/level.dat"); err != nil {
		os.WriteFile("world/level.dat", []byte("fresh world"), 0o644)
	}
	for i, a := range os.Args {
		if a == "--port" && i+1 < len(os.Args) {
			go answerPings(os.Args[i+1])
		}
	}
	cfg, _ := os.ReadFile("server.properties")
	fmt.Fprintf(os.Stderr, "config: %s\n", strings.ReplaceAll(string(cfg), "\n", ";"))
	time.Sleep(100 * time.Millisecond)
	fmt.Println("Done (0.10s)! For help, type \"help\"")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch line {
		case "stop":
			fmt.Println("Stopping server")
			os.Exit(0)
		case "crash":
			fmt.Println("boom")
			os.Exit(3)
		case "hang":
			fmt.Println("ignoring everything now")
			for {
				time.Sleep(time.Hour)
			}
		case "world":
			data, _ := os.ReadFile("world/level.dat")
			fmt.Println("world is:", string(data))
		default:
			fmt.Println("echo:", line)
		}
	}
}
