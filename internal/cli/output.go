package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// ---- color ----

var colorOn = detectColor()

func detectColor() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	if !term.IsTerminal(int(os.Stdout.Fd())) {
		return false
	}
	return enableVT()
}

func paint(code, s string) string {
	if !colorOn || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func bold(s string) string   { return paint("1", s) }
func dim(s string) string    { return paint("2", s) }
func red(s string) string    { return paint("31", s) }
func green(s string) string  { return paint("32", s) }
func yellow(s string) string { return paint("33", s) }
func blue(s string) string   { return paint("34", s) }
func cyan(s string) string   { return paint("36", s) }

func termWidth() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 40 {
		return w
	}
	return 120
}

// ---- tables ----

type cell struct {
	text  string
	color func(string) string
	right bool
}

func tc(text string) cell                            { return cell{text: text} }
func cc(text string, color func(string) string) cell { return cell{text: text, color: color} }
func cr(text string) cell                            { return cell{text: text, right: true} }

// printTable renders rows with padding computed on visible text, so colors
// never break alignment. The last column is truncated to fit the terminal.
func printTable(w io.Writer, header []string, rows [][]cell) {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, r := range rows {
		for i, cl := range r {
			if n := utf8.RuneCountInString(cl.text); n > widths[i] {
				widths[i] = n
			}
		}
	}
	last := len(header) - 1
	used := 0
	for i := 0; i < last; i++ {
		used += widths[i] + 2
	}
	if avail := termWidth() - used - 1; avail > 20 && widths[last] > avail {
		widths[last] = avail
	}
	var hb strings.Builder
	for i, h := range header {
		hb.WriteString(pad(h, widths[i], false))
		if i < last {
			hb.WriteString("  ")
		}
	}
	fmt.Fprintln(w, dim(strings.TrimRight(hb.String(), " ")))
	for _, r := range rows {
		var b strings.Builder
		for i, cl := range r {
			text := cl.text
			if i == last {
				text = truncMiddle(text, widths[i])
			}
			p := pad(text, widths[i], cl.right)
			if i == last {
				p = text
			}
			if cl.color != nil {
				p = strings.Replace(p, text, cl.color(text), 1)
			}
			b.WriteString(p)
			if i < last {
				b.WriteString("  ")
			}
		}
		fmt.Fprintln(w, b.String())
	}
}

func pad(s string, n int, right bool) string {
	k := n - utf8.RuneCountInString(s)
	if k <= 0 {
		return s
	}
	if right {
		return strings.Repeat(" ", k) + s
	}
	return s + strings.Repeat(" ", k)
}

func truncMiddle(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	if n < 10 {
		return string(r[:n])
	}
	head := n * 2 / 3
	tail := n - head - 1
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

// ---- formatting ----

func fmtDuration(ms float64) string {
	switch {
	case ms <= 0:
		return "-"
	case ms < 1000:
		return fmt.Sprintf("%.0fms", ms)
	case ms < 60000:
		return fmt.Sprintf("%.2fs", ms/1000)
	default:
		return fmt.Sprintf("%.1fm", ms/60000)
	}
}

func fmtSize(n int64) string {
	switch {
	case n <= 0:
		return "-"
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

func statusColor(status int, state string) func(string) string {
	switch {
	case state == "failed" || status >= 500:
		return red
	case status >= 400:
		return yellow
	case status >= 300:
		return cyan
	case status >= 200:
		return green
	default:
		return dim
	}
}

func shortID(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func jsonIndent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return buf.Bytes(), err
}

func prettyBody(text string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(t), "", "  ") == nil {
			return buf.String()
		}
	}
	return text
}

func indent(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}
