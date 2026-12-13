package replay

import (
	"fmt"
	"strings"
)

// Shells supported by Curl.
const (
	ShellBash       = "bash"       // bash, zsh, Git Bash, WSL
	ShellPowerShell = "powershell" // PowerShell 7.3+ (uses curl.exe)
	ShellCmd        = "cmd"        // Windows cmd.exe (uses curl.exe)
)

// Curl renders a Spec as a curl command for the given shell.
func Curl(s Spec, shell string) (string, error) {
	var q func(string) string
	exe, cont := "curl", " \\\n  "
	switch shell {
	case "", ShellBash:
		q = quoteBash
	case ShellPowerShell:
		q, exe, cont = quotePowerShell, "curl.exe", " `\n  "
	case ShellCmd:
		if strings.ContainsAny(s.Body, "\r\n") {
			return "", fmt.Errorf("cmd.exe can't pass a multi-line body; use --shell bash or powershell")
		}
		q, exe, cont = quoteCmd, "curl.exe", " ^\n  "
	default:
		return "", fmt.Errorf("unknown shell %q (use bash, powershell or cmd)", shell)
	}
	first := exe
	method := strings.ToUpper(s.Method)
	if !(method == "GET" && s.Body == "") && !(method == "POST" && s.Body != "") {
		first += " -X " + method
	}
	parts := []string{first + " " + q(s.URL)}
	for _, h := range s.Headers {
		parts = append(parts, "-H "+q(h.Name+": "+h.Value))
	}
	if s.Body != "" {
		parts = append(parts, "--data-raw "+q(s.Body))
	}
	parts = append(parts, "--compressed")
	return strings.Join(parts, cont), nil
}

func quoteBash(v string) string {
	if !strings.ContainsAny(v, "'\r\n\t\\") {
		return "'" + v + "'"
	}
	// ANSI-C quoting keeps CR/LF exact (needed for multipart bodies).
	var b strings.Builder
	b.WriteString("$'")
	for _, r := range v {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\r':
			b.WriteString(`\r`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString("'")
	return b.String()
}

func quotePowerShell(v string) string {
	if !strings.ContainsAny(v, "\r\n\t") {
		return "'" + strings.ReplaceAll(v, "'", "''") + "'"
	}
	// Double quotes with backtick escapes keep CR/LF exact.
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range v {
		switch r {
		case '`', '"', '$':
			b.WriteByte('`')
			b.WriteRune(r)
		case '\r':
			b.WriteString("`r")
		case '\n':
			b.WriteString("`n")
		case '\t':
			b.WriteString("`t")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func quoteCmd(v string) string {
	// curl.exe parses its arguments with the MSVC rules: \" is a quote.
	// cmd.exe expands %VAR%, so double the percent signs.
	v = strings.ReplaceAll(v, `"`, `\"`)
	v = strings.ReplaceAll(v, "%", "%%")
	return `"` + v + `"`
}
