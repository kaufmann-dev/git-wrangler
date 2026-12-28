package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/kaufmann-dev/git-wrangler/internal/ui"
	"golang.org/x/term"
)

// progress is one transient status line on stderr. It redraws only when work
// starts or ends: Git and SSH may ask for a password on the same terminal, and a
// timer-driven spinner would erase their prompt. A total of zero means unknown.
type progress struct {
	mu          sync.Mutex
	writer      io.Writer
	interactive bool
	label       string
	total       int
	current     int
	lastWidth   int
	lastRows    int
	closed      bool
	activeKeys  []string
	activeMap   map[string]string
}

var termGetSize = term.GetSize

func newProgress(a *app, label string, total int) *progress {
	interactive := ui.UnicodeEnabled(a.stderr)
	if a.json || total < 1 || (total == 1 && !interactive) {
		return nil
	}
	p := &progress{writer: a.stderr, interactive: interactive, label: label, total: total}
	if interactive {
		p.write("")
	}
	return p
}

// newActivity shows a single step whose size is unknown, only on a terminal.
func newActivity(a *app, label string) *progress {
	if a.json || !ui.UnicodeEnabled(a.stderr) {
		return nil
	}
	p := &progress{writer: a.stderr, interactive: true, label: label}
	p.write("")
	return p
}

// progressClosingWriter erases open progress lines before other text is
// printed, so that the text never lands on a progress line.
type progressClosingWriter struct {
	writer io.Writer
	close  func()
}

func (w progressClosingWriter) Write(p []byte) (int, error) {
	w.close()
	return w.writer.Write(p)
}

func (p *progress) start(detail string) {
	p.startWork(detail, detail)
}

func (p *progress) startWork(key, detail string) {
	if p == nil || detail == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if p.activeMap == nil {
		p.activeMap = make(map[string]string)
	}
	if key == "" {
		key = detail
	}
	if _, exists := p.activeMap[key]; !exists {
		p.activeKeys = append(p.activeKeys, key)
	}
	p.activeMap[key] = detail
	if p.interactive {
		p.write(p.currentDetailLocked())
	}
}

func (p *progress) update(key, detail string) {
	if p == nil || key == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if p.activeMap != nil {
		if _, exists := p.activeMap[key]; exists {
			p.activeMap[key] = detail
			if p.interactive {
				p.write(p.currentDetailLocked())
			}
		}
	}
}

func (p *progress) advance(detail string) {
	p.finish(detail, detail)
}

func (p *progress) finish(key, detail string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	for i, a := range p.activeKeys {
		if a == key {
			p.activeKeys = append(p.activeKeys[:i], p.activeKeys[i+1:]...)
			break
		}
	}
	if p.activeMap != nil {
		delete(p.activeMap, key)
	}
	p.current++
	if p.shouldWrite() {
		p.write(p.detailLocked(detail))
	}
}

func (p *progress) currentDetailLocked() string {
	return p.detailLocked("")
}

func (p *progress) detailLocked(fallback string) string {
	if !p.interactive && fallback != "" {
		return fallback
	}
	if len(p.activeKeys) > 0 {
		key := p.activeKeys[len(p.activeKeys)-1]
		if val, ok := p.activeMap[key]; ok {
			return val
		}
		return key
	}
	if p.interactive {
		return ""
	}
	return fallback
}

func (p *progress) message(detail string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.write(detail)
}

func (p *progress) clear() {
	if p.lastWidth == 0 && p.lastRows == 0 {
		return
	}
	rows := p.lastRows
	if file, ok := p.writer.(*os.File); ok {
		if w, _, err := termGetSize(int(file.Fd())); err == nil && w > 0 && p.lastWidth > 0 {
			currentRows := (p.lastWidth + w - 1) / w
			if currentRows > rows {
				rows = currentRows
			}
		}
	}
	if rows > 1 {
		fmt.Fprintf(p.writer, "\x1b[%dA", rows-1)
	}
	fmt.Fprint(p.writer, "\r\x1b[J")
	p.lastWidth = 0
	p.lastRows = 0
}

func (p *progress) log(message string) {
	if p == nil || message == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if p.interactive {
		p.clear()
		fmt.Fprintln(p.writer, message)
		if p.current > 0 || len(p.activeKeys) > 0 {
			p.write(p.currentDetailLocked())
		}
		return
	}
	fmt.Fprintln(p.writer, message)
}

func (p *progress) done() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if p.interactive {
		p.clear()
	}
	p.closed = true
}

func (p *progress) write(detail string) {
	if p.interactive {
		p.clear()
		prefix := p.label + ": "
		switch {
		case p.total > 1:
			prefix += fmt.Sprintf("[%s] %d/%d ", p.bar(20), p.current, p.total)
		case detail == "":
			prefix = p.label + "..."
		}
		w := 0
		if file, ok := p.writer.(*os.File); ok {
			if tw, _, err := termGetSize(int(file.Fd())); err == nil && tw > 0 {
				w = tw
			}
		}

		if w > 0 {
			// Leave a safety margin of at least 1 column.
			maxDetailWidth := w - visibleWidth(prefix) - 1
			if maxDetailWidth < 0 {
				maxDetailWidth = 0
			}
			detail = truncateToVisibleWidth(detail, maxDetailWidth, "\033[0m")
		}

		line := prefix + detail
		p.lastWidth = visibleWidth(line)
		p.lastRows = 1
		fmt.Fprint(p.writer, line)
		return
	}
	if detail == "" {
		fmt.Fprintf(p.writer, "%s: %d/%d\n", p.label, p.current, p.total)
	} else {
		fmt.Fprintf(p.writer, "%s: %d/%d %s\n", p.label, p.current, p.total, detail)
	}
}

func (p *progress) shouldWrite() bool {
	return p.interactive || p.current == 1 || p.current == p.total || p.current%10 == 0
}

func (p *progress) bar(width int) string {
	filled := p.current * width / p.total
	bar := make([]byte, width)
	for i := range bar {
		if i < filled {
			bar[i] = '#'
		} else {
			bar[i] = '-'
		}
	}
	return string(bar)
}

func visibleWidth(s string) int {
	inSeq := false
	width := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			inSeq = true
			i++
			continue
		}
		if inSeq {
			if (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') {
				inSeq = false
			}
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		width++
		i += size
	}
	return width
}

func truncateToVisibleWidth(s string, maxW int, resetCode string) string {
	if maxW <= 0 {
		return ""
	}
	inSeq := false
	hasSeq := false
	width := 0
	var sb strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			inSeq = true
			hasSeq = true
			sb.WriteByte(s[i])
			i++
			continue
		}
		if inSeq {
			sb.WriteByte(s[i])
			if (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') {
				inSeq = false
			}
			i++
			continue
		}
		if width >= maxW {
			if hasSeq && resetCode != "" {
				sb.WriteString(resetCode)
			}
			break
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		sb.WriteString(s[i : i+size])
		width++
		i += size
	}
	return sb.String()
}
