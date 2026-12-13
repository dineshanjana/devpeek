package nextjs

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name, method, url string
		h                 model.Headers
		kind, id          string
		prefetch          bool
	}{
		{"server action", "POST", "http://localhost:3000/onboarding?step=account",
			model.Headers{"next-action": "605e9b13cc", "Accept": "text/x-component"}, model.KindServerAction, "605e9b13cc", false},
		{"header case", "POST", "http://localhost:3000/x", model.Headers{"Next-Action": "abc"}, model.KindServerAction, "abc", false},
		{"action header on GET is not an action", "GET", "http://localhost:3000/x", model.Headers{"next-action": "abc"}, "", "", false},
		{"rsc navigation", "GET", "http://localhost:3000/app/1?_rsc=ezRP", model.Headers{"rsc": "1"}, model.KindRSC, "", false},
		{"rsc query only", "GET", "http://localhost:3000/app/1?_rsc=ezRP", nil, model.KindRSC, "", false},
		{"rsc prefetch", "GET", "http://localhost:3000/app", model.Headers{"RSC": "1", "Next-Router-Prefetch": "1"}, model.KindRSC, "", true},
		{"plain fetch", "GET", "http://localhost:3000/bff/orgs?x_rsc=1", model.Headers{"accept": "application/json"}, "", "", false},
	}
	for _, c := range cases {
		fw := Classify(c.method, c.url, c.h)
		kind, id, pre := "", "", false
		if fw != nil {
			kind, id, pre = fw.Kind, fw.ActionID, fw.Prefetch
		}
		if kind != c.kind || id != c.id || pre != c.prefetch {
			t.Errorf("%s: got kind=%q id=%q prefetch=%v, want %q %q %v", c.name, kind, id, pre, c.kind, c.id, c.prefetch)
		}
	}
}

func TestFieldName(t *testing.T) {
	for in, want := range map[string]string{
		"_1_ifsc": "ifsc", "_12_password": "password", "ifsc": "ifsc", "_x_y": "_x_y", "_1_": "_1_", "__": "__", "_ACTION_ID": "_ACTION_ID",
	} {
		if got := FieldName(in); got != want {
			t.Errorf("FieldName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRouteOf(t *testing.T) {
	for in, want := range map[string]string{
		"app/onboarding/page": "/onboarding",
		"app/page":            "/",
		"app/app/[org]/clients/[client]/queries/page": "/app/[org]/clients/[client]/queries",
		"app/(marketing)/pricing/page":                "/pricing",
		"app/@modal/login/page":                       "/login",
		"app/api/upload/route":                        "/api/upload",
	} {
		if got := routeOf(in); got != want {
			t.Errorf("routeOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// writeFile creates a file (and its folders) under dir.
func writeFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// A Turbopack monorepo (npm workspaces, app in apps/web): the manifest's filename is relative to
// the workspace root, two levels above the app.
const turbopackManifest = `{
  "node": {
    "605e9b13cc": {
      "workers": {"app/onboarding/page": {"moduleId": "[project]/apps/web/.next-internal/x", "async": false,
        "exportedName": "createAccountStep", "filename": "apps/web/src/features/onboarding/actions.ts"}},
      "layer": {"app/onboarding/page": "action-browser"},
      "filename": "apps/web/src/features/onboarding/actions.ts",
      "exportedName": "createAccountStep"
    },
    "70bd405781": {
      "workers": {"app/app/[org]/queries/page": {"moduleId": "m", "exportedName": "revokeLinkAction", "filename": "apps/web/src/features/queries/actions.ts"}},
      "layer": {}
    }
  },
  "edge": {},
  "encryptionKey": "secret"
}`

const actionsTS = `'use server';
import { z } from 'zod';

const schema = z.object({});

export async function createAccountStep(_prev: StepState, form: FormData) {
  return {};
}
`

const stepFormsTSX = `'use client';
import { useActionState } from 'react';
import { createAccountStep, type StepState } from './actions';
import {
  createAccountStep as other,
} from './actions';

// createAccountStep is used below
export function AccountForm() {
  const [s, act] = useActionState(createAccountStep, {});
  return <form action={act} />;
}
`

func makeMonorepo(t *testing.T) string {
	root := t.TempDir()
	writeFile(t, root, "frontend/apps/web/.next/server/server-reference-manifest.json", turbopackManifest)
	writeFile(t, root, "frontend/apps/web/src/features/onboarding/actions.ts", actionsTS)
	writeFile(t, root, "frontend/apps/web/src/features/onboarding/StepForms.tsx", stepFormsTSX)
	writeFile(t, root, "frontend/apps/web/src/features/queries/actions.ts", "export const revokeLinkAction = async () => {};\n")
	writeFile(t, root, "frontend/apps/web/node_modules/pkg/index.js", "createAccountStep()\n")
	writeFile(t, root, "frontend/package.json", "{}")
	return root
}

func TestLookupFromRoot(t *testing.T) {
	root := makeMonorepo(t)
	x := NewIndex([]string{root})
	sa := x.Lookup("605e9b13cc", nil)
	if sa == nil {
		t.Fatal("action not found")
	}
	wantFile := filepath.ToSlash(filepath.Join(root, "frontend/apps/web/src/features/onboarding/actions.ts"))
	if sa.Name != "createAccountStep" || sa.File != wantFile || sa.Line != 6 {
		t.Errorf("got %+v, want createAccountStep at %s:6", sa, wantFile)
	}
	if !reflect.DeepEqual(sa.Pages, []string{"/onboarding"}) {
		t.Errorf("pages = %v", sa.Pages)
	}
	// Only the real call site: imports, comments, node_modules and the
	// definition file are skipped.
	wantUse := filepath.ToSlash(filepath.Join(root, "frontend/apps/web/src/features/onboarding/StepForms.tsx")) + ":10"
	if !reflect.DeepEqual(sa.UsedIn, []string{wantUse}) {
		t.Errorf("used_in = %v, want [%s]", sa.UsedIn, wantUse)
	}

	// Name only in the worker entry (top-level fields missing), const export.
	sb := x.Lookup("70bd405781", nil)
	if sb == nil || sb.Name != "revokeLinkAction" || sb.Line != 1 || !reflect.DeepEqual(sb.Pages, []string{"/app/[org]/queries"}) {
		t.Errorf("revokeLinkAction lookup = %+v", sb)
	}
	if x.Lookup("unknown", nil) != nil {
		t.Error("unknown id should not resolve")
	}
}

func TestLookupFromStackHints(t *testing.T) {
	root := makeMonorepo(t)
	x := NewIndex([]string{t.TempDir()}) // started somewhere unrelated
	if x.Lookup("605e9b13cc", nil) != nil {
		t.Fatal("should not be found without hints")
	}
	frames := []model.StackFrame{{
		Function:   "fetchServerAction",
		SourceFile: filepath.ToSlash(filepath.Join(root, "frontend/node_modules/next/src/client/server-action-reducer.ts")),
	}}
	hints := ProjectDirs(frames)
	if len(hints) != 1 || !strings.EqualFold(hints[0], filepath.Join(root, "frontend")) {
		t.Fatalf("ProjectDirs = %v", hints)
	}
	if sa := x.Lookup("605e9b13cc", hints); sa == nil || sa.Name != "createAccountStep" {
		t.Fatalf("lookup with hints = %+v", sa)
	}
	// The learned folder is remembered for later lookups without a stack.
	x.results = map[string]resultCache{}
	if sa := x.Lookup("605e9b13cc", nil); sa == nil {
		t.Fatal("learned project dir was not reused")
	}
}

func TestLookupReloadsChangedManifest(t *testing.T) {
	root := makeMonorepo(t)
	x := NewIndex([]string{root})
	if x.Lookup("newaction", nil) != nil {
		t.Fatal("unexpected")
	}
	p := filepath.Join(root, "frontend/apps/web/.next/server/server-reference-manifest.json")
	updated := strings.Replace(turbopackManifest, `"70bd405781"`, `"newaction"`, 1)
	if err := os.WriteFile(p, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	later := st.ModTime().Add(2e9)
	_ = os.Chtimes(p, later, later)
	if sa := x.Lookup("newaction", nil); sa == nil || sa.Name != "revokeLinkAction" {
		t.Errorf("changed manifest not reloaded: %+v", sa)
	}
}

func TestLookupIgnoresBrokenManifest(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "app/.next/server/server-reference-manifest.json", "{not json")
	if NewIndex([]string{root}).Lookup("x", nil) != nil {
		t.Error("broken manifest should resolve nothing")
	}
}

func TestInternalField(t *testing.T) {
	for name, want := range map[string]bool{
		"$ACTION_REF_1": true, "$ACTION_1:0": true, "$ACTION_KEY": true, "1_$ACTION_ID_abc": true, "0": true, "12": true,
		"ifsc": false, "_1_ifsc": false, "last4": false, "": false,
	} {
		if got := InternalField(name); got != want {
			t.Errorf("InternalField(%q) = %v, want %v", name, got, want)
		}
	}
}
