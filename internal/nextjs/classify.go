// Package nextjs recognises Next.js framework requests (server actions and
// React Server Components fetches) and maps server action IDs back to the
// function that implements them.
package nextjs

import (
	"net/url"
	"strings"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Classify inspects a request's method, URL and headers and returns its
// framework info, or nil for an ordinary request.
//
// Next.js sends a server action as a POST to the current page URL with a
// Next-Action header holding the action ID. Router navigations and prefetches
// fetch an RSC payload with an "RSC: 1" header and a "_rsc" cache-busting
// query parameter.
func Classify(method, rawURL string, h model.Headers) *model.Framework {
	var action, rsc, prefetch string
	for k, v := range h {
		switch strings.ToLower(k) {
		case "next-action":
			action = strings.TrimSpace(v)
		case "rsc":
			rsc = strings.TrimSpace(v)
		case "next-router-prefetch":
			prefetch = strings.TrimSpace(v)
		}
	}
	if action != "" && strings.EqualFold(method, "POST") {
		return &model.Framework{Name: "nextjs", Kind: model.KindServerAction, ActionID: action}
	}
	if rsc == "1" || hasRSCParam(rawURL) {
		return &model.Framework{Name: "nextjs", Kind: model.KindRSC, Prefetch: prefetch == "1"}
	}
	return nil
}

func hasRSCParam(raw string) bool {
	i := strings.IndexByte(raw, '?')
	if i < 0 || !strings.Contains(raw[i:], "_rsc=") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	_, ok := u.Query()["_rsc"]
	return ok
}

// FieldName strips the "_1_" style prefix Next.js adds to form fields of
// actions that use useActionState, so "_1_ifsc" reads as "ifsc".
func FieldName(name string) string {
	if len(name) < 3 || name[0] != '_' {
		return name
	}
	i := 1
	for i < len(name) && name[i] >= '0' && name[i] <= '9' {
		i++
	}
	if i > 1 && i < len(name)-1 && name[i] == '_' {
		return name[i+1:]
	}
	return name
}

// InternalField reports whether a server action form field is Next.js
// plumbing rather than user input: "$ACTION_REF_1", "1_$ACTION_KEY",
// "$ACTION_1:0", and the bare numeric fields holding serialized arguments.
func InternalField(name string) bool {
	if strings.Contains(name, "$ACTION") {
		return true
	}
	if name == "" {
		return false
	}
	for _, c := range name {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
