package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/guide"
)

// GEN-9: the administrator edits a guide part; the guide page shows it,
// the audit log names the part but never its text (ACC-8), and the part
// can be reset to Lineup's text.
func TestAdminGuides(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()

	code, body := f.get(t, "/admin/guides")
	if code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	want(t, body, "Shared parts", "Morning, positions 1 to 9 (the stack)", "Standing by",
		`href="/admin/guides/L3"`, `href="/admin/guides/WC"`, "Lineup's text", `aria-current="page">Guides`)

	code, body = f.get(t, "/admin/guides/L3")
	if code != http.StatusOK {
		t.Fatalf("edit: %d", code)
	}
	want(t, body, "Guide: Lakeside 3", "<textarea", "sections marked 3", "How it reads now")
	if strings.Contains(body, "Reset to") {
		t.Error("reset offered for a default part")
	}
	if p, _ := guide.Get(ctx, f.d, "L3"); p.Edited {
		t.Error("GET changed the part")
	}

	// A refused save keeps the text and changes nothing.
	code, _, body = f.post(t, "/admin/guides/L3", url.Values{"body": {"   "}})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("empty: %d", code)
	}
	want(t, body, "Error: Guide", "Enter the guide text", `aria-invalid="true"`)

	text := "Serve rows 1 to 4 on Lakeside.\n\n1. Start at the front\n2. Work back <slowly>"
	code, h, _ := f.post(t, "/admin/guides/L3", url.Values{"body": {text}})
	if code != http.StatusSeeOther || h.Get("Location") != "/admin/guides/L3?done=guide-saved" {
		t.Fatalf("save: %d %s", code, h.Get("Location"))
	}
	_, body = f.get(t, "/admin/guides/L3?done=guide-saved")
	want(t, body, "Guide saved", "Your text is in use", "Reset to Lineup's text", "Work back &lt;slowly&gt;")

	_, _, body = f.do(t, "GET", "/guide/L3", "")
	want(t, body, "Serve rows 1 to 4 on Lakeside.", "<li>Start at the front</li>", "&lt;slowly&gt;", "Line up at the back")
	if strings.Contains(body, "<slowly>") {
		t.Error("guide text not escaped")
	}

	// The shared part shows on every position that shares it.
	f.post(t, "/admin/guides/morning-stack", url.Values{"body": {"Walk slowly and together."}})
	for _, p := range []string{"/guide/L1", "/guide/W9"} {
		_, _, body = f.do(t, "GET", p, "")
		want(t, body, "Walk slowly and together.")
	}
	_, _, body = f.do(t, "GET", "/guide/L10", "")
	if strings.Contains(body, "Walk slowly") {
		t.Error("position 10 shows the stack's part")
	}

	es, _ := audit.List(ctx, f.d, 10)
	var edits int
	for _, e := range es {
		if e.Kind != audit.Guide {
			continue
		}
		edits++
		if strings.Contains(e.Detail, "rows") || strings.Contains(e.Detail, "slowly") {
			t.Errorf("audit holds guide text: %+v", e)
		}
	}
	if edits != 2 {
		t.Errorf("%d guide audit entries, want 2", edits)
	}

	code, h, _ = f.post(t, "/admin/guides/L3/reset", url.Values{})
	if code != http.StatusSeeOther || !strings.HasSuffix(h.Get("Location"), "done=guide-reset") {
		t.Fatalf("reset: %d %s", code, h.Get("Location"))
	}
	if p, _ := guide.Get(ctx, f.d, "L3"); p.Edited {
		t.Error("reset left the edit")
	}
	es, _ = audit.List(ctx, f.d, 1)
	if es[0].Kind != audit.Guide || es[0].Action != "reset to default" || es[0].Subject != "Lakeside 3 (L3)" {
		t.Errorf("reset audit: %+v", es[0])
	}
	_, body = f.get(t, "/admin/audit")
	want(t, body, "Guide: Lakeside 3 (L3)")

	if code, _ := f.get(t, "/admin/guides/Z9"); code != http.StatusNotFound {
		t.Errorf("unknown part: %d", code)
	}
	if code, _, _ := f.post(t, "/admin/guides/Z9", url.Values{"body": {"x"}}); code != http.StatusNotFound {
		t.Errorf("save unknown part: %d", code)
	}
}
