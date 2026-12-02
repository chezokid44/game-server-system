// fakegame is a stand-in dedicated server used by the tests. It writes a
// "world", prints a ready line, echoes console commands and exits on "stop".
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"
)

func main() {
	fmt.Println("fakegame starting with args:", strings.Join(os.Args[1:], " "))
	os.MkdirAll("world", 0o755)
	if _, err := os.Stat("world/level.dat"); err != nil {
		os.WriteFile("world/level.dat", []byte("fresh world"), 0o644)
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
