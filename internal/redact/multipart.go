package redact

import (
	"strings"

	"github.com/dineshanjana/devpeek/internal/nextjs"
)

// FormPart is one field of a multipart/form-data body.
type FormPart struct {
	Name     string `json:"name"`
	Filename string `json:"filename,omitempty"` // set for file uploads
	Value    string `json:"value"`              // empty for file uploads
}

// ParseMultipart splits a captured multipart/form-data body into its parts.
// The boundary is taken from the first line, so the Content-Type header is
// not needed. ok is false if the text doesn't look like multipart data.
func ParseMultipart(s string) (parts []FormPart, ok bool) {
	boundary, rest, found := strings.Cut(s, "\r\n")
	if !found || !strings.HasPrefix(boundary, "--") || len(boundary) < 4 || strings.ContainsAny(boundary, " \t") {
		return nil, false
	}
	for _, chunk := range strings.Split(rest, "\r\n"+boundary) {
		if strings.HasPrefix(chunk, "--") { // closing boundary
			break
		}
		chunk = strings.TrimPrefix(chunk, "\r\n")
		head, body, found := strings.Cut(chunk, "\r\n\r\n")
		if !found {
			continue
		}
		p := FormPart{}
		for _, h := range strings.Split(head, "\r\n") {
			k, v, _ := strings.Cut(h, ":")
			if !strings.EqualFold(strings.TrimSpace(k), "content-disposition") {
				continue
			}
			p.Name = dispositionParam(v, "name")
			p.Filename = dispositionParam(v, "filename")
		}
		if p.Name == "" && p.Filename == "" {
			continue
		}
		if p.Filename == "" {
			p.Value = body
		}
		parts = append(parts, p)
	}
	return parts, len(parts) > 0
}

func dispositionParam(v, key string) string {
	for _, f := range strings.Split(v, ";") {
		k, val, found := strings.Cut(strings.TrimSpace(f), "=")
		if found && strings.EqualFold(k, key) {
			return strings.Trim(val, `"`)
		}
	}
	return ""
}

// multipartBody redacts sensitive fields in a multipart body, keeping its
// layout. Field names are matched like JSON fields; a "_1_" prefix (added by
// Next.js server actions) is ignored when matching.
func (rd *Redactor) multipartBody(s, path string, rep *Report) (string, bool) {
	boundary, _, found := strings.Cut(s, "\r\n")
	if !found || !strings.HasPrefix(boundary, "--") {
		return "", false
	}
	if _, ok := ParseMultipart(s); !ok {
		return "", false
	}
	chunks := strings.Split(s, "\r\n"+boundary)
	for i, chunk := range chunks {
		head, body, found := strings.Cut(chunk, "\r\n\r\n")
		if !found {
			continue
		}
		name := ""
		for _, h := range strings.Split(head, "\r\n") {
			k, v, _ := strings.Cut(h, ":")
			if strings.EqualFold(strings.TrimSpace(k), "content-disposition") {
				name = dispositionParam(v, "name")
			}
		}
		if name == "" {
			continue
		}
		if rd.fields[normalizeKey(name)] || rd.fields[normalizeKey(nextjs.FieldName(name))] {
			chunks[i] = head + "\r\n\r\n‹redacted›"
			rep.add(path + "." + name)
			continue
		}
		chunks[i] = head + "\r\n\r\n" + rd.Text(body, path+"."+name, rep)
	}
	return strings.Join(chunks, "\r\n"+boundary), true
}
