// Package textdiff produces small unified line diffs for terminal output.
package textdiff

import (
	"fmt"
	"strings"
)

// maxCells bounds the LCS table (lines(a) * lines(b)).
const maxCells = 4_000_000

// Unified returns a unified-style diff of a and b with ctx lines of
// context, at most maxLines output lines. It returns "" when a == b, and a
// one-line note when the inputs are too large to diff.
func Unified(a, b string, ctx, maxLines int) string {
	if a == b {
		return ""
	}
	al, bl := split(a), split(b)
	if len(al)*len(bl) > maxCells {
		return fmt.Sprintf("(too large to diff: %d vs %d lines)", len(al), len(bl))
	}
	ops := diffOps(al, bl)

	// Mark which ops to print: changes plus ctx lines around them.
	show := make([]bool, len(ops))
	for i, o := range ops {
		if o.kind != ' ' {
			for j := max(0, i-ctx); j <= min(len(ops)-1, i+ctx); j++ {
				show[j] = true
			}
		}
	}
	var sb strings.Builder
	lines, gap := 0, false
	for i, o := range ops {
		if !show[i] {
			gap = true
			continue
		}
		if gap && lines > 0 {
			sb.WriteString("…\n")
			lines++
		}
		gap = false
		if maxLines > 0 && lines >= maxLines {
			sb.WriteString("… (diff truncated)\n")
			break
		}
		sb.WriteByte(o.kind)
		sb.WriteByte(' ')
		sb.WriteString(o.text)
		sb.WriteByte('\n')
		lines++
	}
	return sb.String()
}

type op struct {
	kind byte // ' ', '-', '+'
	text string
}

func split(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// diffOps computes an LCS-based edit script.
func diffOps(a, b []string) []op {
	n, m := len(a), len(b)
	// lcs[i][j] = LCS length of a[i:] and b[j:]
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var out []op
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, op{' ', a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, op{'-', a[i]})
			i++
		default:
			out = append(out, op{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, op{'-', a[i]})
	}
	for ; j < m; j++ {
		out = append(out, op{'+', b[j]})
	}
	return out
}
