package servers

import (
	"os"
	"sync"
	"time"
)

// LogLine is one line of console or agent output.
type LogLine struct {
	Seq    int64     `json:"seq"`
	Time   time.Time `json:"time"`
	Stream string    `json:"stream"` // stdout, stderr, stdin or agent
	Text   string    `json:"text"`
}

// logBuffer keeps recent console lines in memory, appends them to a log file
// and fans them out to live subscribers.
type logBuffer struct {
	mu    sync.Mutex
	lines []LogLine
	max   int
	seq   int64
	subs  map[chan LogLine]struct{}
	file  *os.File
}

func newLogBuffer(max int) *logBuffer {
	return &logBuffer{max: max, subs: map[chan LogLine]struct{}{}}
}

// setFile switches the on-disk log; the previous file is closed.
func (b *logBuffer) setFile(f *os.File) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.file != nil {
		b.file.Close()
	}
	b.file = f
}

func (b *logBuffer) add(stream, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	l := LogLine{Seq: b.seq, Time: time.Now().UTC(), Stream: stream, Text: text}
	b.lines = append(b.lines, l)
	if len(b.lines) > b.max {
		// Drop the oldest quarter at once to avoid copying on every line.
		n := b.max / 4
		if n < 1 {
			n = 1
		}
		b.lines = append([]LogLine(nil), b.lines[n:]...)
	}
	if b.file != nil {
		prefix := ""
		switch stream {
		case "agent":
			prefix = "[agent] "
		case "stdin":
			prefix = "> "
		}
		b.file.WriteString(l.Time.Format(time.RFC3339) + " " + prefix + text + "\n")
	}
	for ch := range b.subs {
		select {
		case ch <- l:
		default: // slow subscriber: drop rather than block the game
		}
	}
}

// tail returns up to n most recent lines, optionally only those after seq.
func (b *logBuffer) tail(n int, after int64) []LogLine {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []LogLine
	for _, l := range b.lines {
		if l.Seq > after {
			out = append(out, l)
		}
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return append([]LogLine(nil), out...)
}

func (b *logBuffer) subscribe() (chan LogLine, func()) {
	ch := make(chan LogLine, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

func (b *logBuffer) close() {
	b.setFile(nil)
}
